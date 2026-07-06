package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/tommoulard/atteler/pkg/session"
	"github.com/tommoulard/atteler/pkg/sessionimport"
)

// importExternalSession copies a session recorded by another coding tool into
// atteler's session store under the same ID so the normal load path can
// resume it. A session that was already imported is left untouched, so
// atteler-side continuations survive repeated --session-type invocations.
func importExternalSession(ctx context.Context, opts cliOptions, store *session.Store) error {
	source, err := sessionimport.NormalizeSource(opts.sessionType)
	if err != nil {
		return fmt.Errorf("import session: %w", err)
	}

	ref := strings.TrimSpace(firstNonEmpty(opts.replayRef, opts.showSessionRef, opts.summarySessionRef, opts.exportRef, opts.sessionRef))
	if ref == "" {
		return errors.New("import session: --session-type requires the external session ID via --session-id or --session")
	}

	if externalSessionAlreadyImported(store, ref) {
		return nil
	}

	if authErr := authorizeSessionStoreWrite(ctx, store, session.Session{ID: ref}, "import external session"); authErr != nil {
		return fmt.Errorf("import session: %w", authErr)
	}

	imported, err := sessionimport.Importer{}.Import(ref, source)
	if err != nil {
		return fmt.Errorf("import session: %w", err)
	}

	if err := store.Save(imported); err != nil {
		return fmt.Errorf("import session: save: %w", err)
	}

	return nil
}

// externalSessionAlreadyImported reports whether the store already holds a
// session under ref, either as an event log or as a legacy JSON projection.
func externalSessionAlreadyImported(store *session.Store, ref string) bool {
	if path := store.EventLogPath(ref); path != "" {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}

	if path := store.Path(ref); path != "" {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}

	return false
}
