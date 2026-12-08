package migration

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
)

//go:embed testdata/legacy-047.json
var legacyManifestJSON []byte

type catalogDelta struct {
	Name   string            `json:"name"`
	Before map[string]string `json:"before"`
	After  map[string]string `json:"after"`
}
type legacyManifest struct {
	PostgresMajor int               `json:"postgresMajor"`
	Files         map[string]string `json:"files"`
	Baseline      []string          `json:"baseline"`
	Catalog       map[string]string `json:"catalog"`
	Deltas        []catalogDelta    `json:"deltas"`
}

// InspectLegacy accepts a known complete schema, never infers a migration
// prefix from a single latest column. The returned names describe adoption of
// current structure, not a recovered historical execution log.
func InspectLegacy(ctx context.Context, conn *pgx.Conn, files []Migration) ([]string, error) {
	actual, err := readCatalog(ctx, conn)
	if err != nil {
		return nil, dbError("inspect legacy catalog", err)
	}
	if len(actual) == 0 {
		return nil, nil
	}
	var manifest legacyManifest
	if err := json.Unmarshal(legacyManifestJSON, &manifest); err != nil {
		return nil, fmt.Errorf("invalid legacy manifest: %w", err)
	}
	var serverVersion int
	if err := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&serverVersion); err != nil {
		return nil, dbError("inspect legacy server version", err)
	}
	if serverVersion/10000 != manifest.PostgresMajor {
		return nil, fmt.Errorf("legacy adoption requires PostgreSQL %d; detected %d", manifest.PostgresMajor, serverVersion/10000)
	}
	packaged := make(map[string]string, len(files))
	for _, f := range files {
		packaged[f.Name] = f.SHA256
	}
	for name, hash := range manifest.Files {
		if packaged[name] != hash {
			return nil, fmt.Errorf("legacy manifest does not match migration %s", name)
		}
	}
	expected := make(map[string]string, len(manifest.Catalog))
	for k, v := range manifest.Catalog {
		expected[k] = v
	}
	applied := append([]string(nil), manifest.Baseline...)
	states := make(map[string]bool)
	for _, delta := range manifest.Deltas {
		keys := make(map[string]bool)
		for k := range delta.Before {
			keys[k] = true
		}
		for k := range delta.After {
			keys[k] = true
		}
		before, after := true, true
		for k := range keys {
			if actual[k] != delta.Before[k] {
				before = false
			}
			if actual[k] != delta.After[k] {
				after = false
			}
		}
		if !before && !after {
			return nil, fmt.Errorf("legacy schema has partial or changed objects for %s; automatic adoption refused", delta.Name)
		}
		if after {
			states[delta.Name] = true
			applied = append(applied, delta.Name)
			for k := range keys {
				delete(expected, k)
			}
			for k, v := range delta.After {
				expected[k] = v
			}
		}
	}
	if states["053_chat_session_history_revision.sql"] && !states["052_chat_session_context_summary.sql"] {
		return nil, fmt.Errorf("legacy history revision exists without complete summary schema")
	}
	keys := make([]string, 0, len(expected)+len(actual))
	seen := map[string]bool{}
	for k := range expected {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range actual {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if expected[k] != actual[k] {
			return nil, fmt.Errorf("legacy schema differs at %s; requires a complete 047-or-later SQL schema before automatic adoption", k)
		}
	}
	sort.Strings(applied)
	return applied, nil
}

// Historical 004 probes constraints by name across the whole database. Never
// silently initialize a schema without its visibility constraint because an
// unrelated schema happens to have the same name. Existing applied files stay
// immutable; operators can use a separate database for the new installation.
func validateHistoricalPrerequisites(ctx context.Context, conn *pgx.Conn, files []Migration, recorded map[string]string, target string) error {
	const name = "004_kb_workspace.sql"
	if recorded[name] != "" || (target != "" && target < name) {
		return nil
	}
	present := false
	for _, f := range files {
		if f.Name == name {
			present = true
			break
		}
	}
	if !present {
		return nil
	}
	var conflict bool
	err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conname='knowledge_bases_visibility_check' AND connamespace <> current_schema()::regnamespace)`).Scan(&conflict)
	if err != nil {
		return dbError("check historical migration prerequisites", err)
	}
	if conflict {
		return fmt.Errorf("004_kb_workspace.sql has a cross-schema constraint-name conflict; initialize this installation in a separate database")
	}
	return nil
}
