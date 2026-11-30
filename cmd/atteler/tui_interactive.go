package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/tommoulard/atteler/pkg/events"
	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/session"
)

func runInteractive(ctx context.Context, state appState) error {
	ctx = contextWithPermissionAuditMetadata(ctx, state.sessionStore, state.sessionState, state.selectedAgent, state.selectedModel)
	ctx = contextWithTUIDefaultPermissionBlock(ctx, state.permissionPolicy)

	restoreShiftEnterReporting := enableTerminalShiftEnterReporting(os.Stdout)

	restoreTerminalKeyboard := func() {
		if restoreShiftEnterReporting == nil {
			return
		}

		restoreShiftEnterReporting()
		restoreShiftEnterReporting = nil
	}
	defer restoreTerminalKeyboard()

	fmt.Println(promptStyle.Render("atteler") + dimStyle.Render("  Ctrl+D to quit, "+promptInputHelp))

	if len(state.loadedConfigPaths) > 0 {
		fmt.Println(dimStyle.Render("  Config: " + strings.Join(state.loadedConfigPaths, ", ")))
	}

	fmt.Println(dimStyle.Render("  Session: " + state.sessionState.ID + " (" + state.sessionStore.Path(state.sessionState.ID) + ")"))
	fmt.Println(dimStyle.Render("  Permission policy: ") + pickerSelectedStyle.Render(permissionPolicySummary(state.permissionPolicy)))

	if state.sessionState.Title != "" {
		fmt.Println(dimStyle.Render("  Title: ") + pickerSelectedStyle.Render(state.sessionState.Title))
	}

	if len(state.sessionState.Tags) > 0 {
		fmt.Println(dimStyle.Render("  Tags: ") + pickerSelectedStyle.Render(strings.Join(state.sessionState.Tags, ", ")))
	}

	if len(state.providers) > 0 {
		sort.Strings(state.providers)
		fmt.Println(dimStyle.Render("  Connected providers: ") + pickerProviderStyle.Render(strings.Join(state.providers, ", ")))
	}

	printStartupPromptSuggestionStatus(state)

	if summary := startupProviderReadinessSummary(state.providerReadiness); summary != "" {
		fmt.Println(warnStyle.Render("  Provider readiness: " + summary))
	}

	if agents := state.agentRegistry.List(); len(agents) > 0 {
		fmt.Println(dimStyle.Render("  Agents: ") + pickerProviderStyle.Render(strings.Join(agents, ", ")))
	}

	if state.worktreeInfo != nil {
		fmt.Println(dimStyle.Render("  Worktree: ") + pickerProviderStyle.Render(state.worktreeInfo.Path) +
			dimStyle.Render(" (branch ") + pickerSelectedStyle.Render(state.worktreeInfo.Branch) + dimStyle.Render(")"))
	}

	if len(state.sessionState.Messages) > 0 {
		fmt.Println(dimStyle.Render("  Loaded transcript:"))
		printTranscript(state.sessionState)
	}

	// In TUI mode the runner's logger has to stay quiet — stderr writes would
	// bleed onto bubbletea's alt-screen rendering. Swap only the compact line
	// logger so durable ledger state and queued non-blocking deliveries remain
	// attached to the app-state runner. Utility commands and one-shot mode keep
	// the stderr logger.
	state.hookRunner = hookRunnerWithLogger(state, nil)
	sessionGeneration := appStateSessionGeneration(state)

	emitHookWarning(ctx, state.hookRunner, events.Event{
		Type:        events.SessionStart,
		SessionID:   state.sessionState.ID,
		SessionPath: state.sessionStore.Path(state.sessionState.ID),
		Agent:       state.selectedAgent,
		Model:       state.selectedModel,
		Metadata: sessionRunEventMetadata(
			state.agentLoopBudget,
			state.autonomy,
			sessionGeneration.ReasoningLevel,
			sessionGeneration.ModelMode,
		),
	})

	interactiveModel := initialModel(
		ctx,
		state.registry,
		state.agentRegistry,
		state.hookRunner,
		state.sessionStore,
		state.stateStore,
		state.sessionState,
		state.contextOptions,
		state.configuredReferences,
		state.referenceContext,
		state.referenceManifest,
		state.referenceContextEstimator,
		state.vectorConfig,
		state.skillLearningStoreDir,
		state.skillLearningSkillDir,
		state.skillLearningEnabled,
		state.sessionStore.Path(state.sessionState.ID),
		state.cwd,
		state.selectedModel,
		state.selectedAgent,
		state.fallbackModels,
		state.generationDefaults,
		state.generationOverrides,
		state.agentLoopBudget,
		state.autonomy,
		state.agentLoopCheckpointInterval,
		state.maxInputTokens,
		state.modelLocked,
		state.promptLocalOnly,
		state.promptSuggestionConsent,
		state.idleSuggestionBudget,
		state.worktreeInfo,
		state.promptContextCache,
		state.permissionPolicy,
	)
	interactiveModel.mcpTools = state.mcpTools

	finalModel, err := runInteractiveProgram(interactiveModel)

	restoreTerminalKeyboard()

	// Once the program exits, restore the stderr logger so SessionEnd / Error
	// events are visible after the TUI has released the screen.
	state.hookRunner = hookRunnerWithLogger(state, os.Stderr)

	if err != nil {
		emitHookWarning(ctx, state.hookRunner, events.Event{
			Type:        events.Error,
			SessionID:   state.sessionState.ID,
			SessionPath: state.sessionStore.Path(state.sessionState.ID),
			Agent:       state.selectedAgent,
			Model:       state.selectedModel,
			Error:       err.Error(),
			Metadata:    llm.ProviderFailureMetadata(err),
		})

		return fmt.Errorf("run TUI: %w", err)
	}

	finalSession := state.sessionState

	if m, ok := finalModel.(model); ok {
		printTokenUsageSummary(os.Stderr, m.tokenUsage)
		finalSession = m.sessionState
	}

	if state.sessionStore != nil && finalSession.ID != "" {
		saveFinalInteractiveSession(ctx, state, finalSession)
		printSessionReuseHint(os.Stderr, resolveSpawnBinary(""), state.sessionStore, finalSession.ID)
	}

	emitHookWarning(ctx, state.hookRunner, events.Event{
		Type:        events.SessionEnd,
		SessionID:   finalSession.ID,
		SessionPath: state.sessionStore.Path(finalSession.ID),
		Agent:       finalSession.DefaultAgent,
		Model:       finalSession.DefaultModel,
		Metadata: sessionRunEventMetadata(
			finalSession.AgentLoopBudget,
			state.autonomy,
			firstNonEmpty(finalSession.DefaultReasoningLevel, sessionGeneration.ReasoningLevel),
			firstNonEmpty(finalSession.DefaultModelMode, sessionGeneration.ModelMode),
		),
	})

	return finalizeWorktree(contextWithPostTUIPermissionPrompt(ctx, state.permissionPolicy), &state)
}

func appStateSessionGeneration(state appState) generationSettings {
	var activeAgent agentSelection

	if state.selectedAgent != "" && state.agentRegistry != nil {
		if configuredAgent, ok := state.agentRegistry.Get(state.selectedAgent); ok {
			activeAgent = agentSelection{name: state.selectedAgent, agent: configuredAgent, ok: true}
		}
	}

	return generationForRequest(state.generationDefaults, state.generationOverrides, activeAgent)
}

func saveFinalInteractiveSession(ctx context.Context, state appState, finalSession session.Session) {
	if err := authorizeSessionStoreWrite(ctx, state.sessionStore, finalSession, "save final TUI session"); err != nil {
		fmt.Fprintln(os.Stderr, "warning: could not save session on exit: "+err.Error())

		return
	}

	if err := state.sessionStore.Save(finalSession); err != nil {
		fmt.Fprintln(os.Stderr, "warning: could not save session on exit: "+err.Error())

		return
	}

	emitFileWriteWarning(ctx, state.hookRunner, finalSession, state.sessionStore.Path(finalSession.ID), finalSession.DefaultAgent, "session")
}

func printStartupPromptSuggestionStatus(state appState) {
	if state.promptLocalOnly {
		fmt.Println(dimStyle.Render("  Prompt suggestions: local-only (--prompt-local-only overrides saved opt-ins)"))

		return
	}

	if !state.promptSuggestionConsent.allowsModelBacked() {
		fmt.Println(dimStyle.Render("  Prompt suggestions: local-only (/suggestions session|folder|global to opt in)"))

		return
	}

	fmt.Println(warnStyle.Render("  Prompt suggestions: model-backed " + string(state.promptSuggestionConsent) + " scope; private file/task/issue context omitted"))
}

func startupProviderReadinessSummary(report llm.ProviderReadinessReport) string {
	var unavailable []string

	unavailable = append(unavailable, startupDefaultSelectionWarnings(report.Default)...)

	for i := range report.Providers {
		provider := &report.Providers[i]
		if !provider.Configured && !provider.Requested {
			continue
		}

		switch provider.Status {
		case llm.ProviderStatusDisabled:
			unavailable = append(unavailable, provider.Name+" disabled")
		case llm.ProviderStatusMissingCredential:
			unavailable = append(unavailable, provider.Name+" missing credentials")
		case llm.ProviderStatusFailed, llm.ProviderStatusFailedHealthCheck:
			reason := provider.Name + " " + string(provider.Status)
			if provider.Error != nil {
				reason += ": " + truncateStartupReadinessError(llm.ProviderFailureSummary(provider.Error))
			}

			unavailable = append(unavailable, reason)
		}
	}

	if len(unavailable) == 0 {
		return ""
	}

	sort.Strings(unavailable)

	return strings.Join(unavailable, "; ")
}

func startupDefaultSelectionWarnings(report llm.DefaultSelectionReport) []string {
	var warnings []string

	if report.ProviderError != nil {
		provider := strings.TrimSpace(report.Provider)
		if provider == "" {
			provider = "<empty>"
		}

		warnings = append(warnings, "default provider "+provider+" ignored: "+
			truncateStartupReadinessError(report.ProviderError.Error()))
	}

	if report.ModelError != nil {
		model := strings.TrimSpace(report.Model)
		if model == "" {
			model = "<empty>"
		}

		warnings = append(warnings, "default model "+model+" ignored: "+
			truncateStartupReadinessError(report.ModelError.Error()))
	}

	return warnings
}

func truncateStartupReadinessError(msg string) string {
	msg = strings.TrimSpace(llm.RedactDiagnosticMessage(msg))

	const maxLen = 120
	if len(msg) <= maxLen {
		return msg
	}

	return msg[:maxLen] + "…"
}

func hookRunnerWithLogger(state appState, logWriter io.Writer) *events.Runner {
	if state.hookRunner == nil {
		return events.NewRunnerWithLoggerAndObservers(state.hookConfig, logWriter, state.eventObservers...)
	}

	return state.hookRunner.WithLoggerAndObservers(logWriter, state.eventObservers...)
}

func printSessionReuseHint(w io.Writer, binary string, store *session.Store, sessionID string) {
	command := formatSessionReuseCommand(binary, store, sessionID)
	if command == "" || w == nil {
		return
	}

	fmt.Fprintln(w, "reuse session: "+command)
}

func formatSessionReuseCommand(binary string, store *session.Store, sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}

	binary = strings.TrimSpace(binary)
	if binary == "" {
		binary = "atteler"
	}

	args := []string{binary}
	if store != nil && strings.TrimSpace(store.Dir()) != "" {
		args = append(args, "--session-dir", store.Dir())
	}

	args = append(args, "--session-id", sessionID)

	quoted := make([]string, len(args))
	for i, arg := range args {
		if isSimpleShellWord(arg) {
			quoted[i] = arg
		} else {
			quoted[i] = shellQuote(arg)
		}
	}

	return strings.Join(quoted, " ")
}

func isSimpleShellWord(value string) bool {
	if value == "" {
		return false
	}

	for _, r := range value {
		if !isSimpleShellWordRune(r) {
			return false
		}
	}

	return true
}

func isSimpleShellWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		strings.ContainsRune("@%_+=:,./-", r)
}
