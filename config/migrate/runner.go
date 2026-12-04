// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"fmt"
	"os"
)

// Runner executes all registered migrations in version-ascending order.
// It is wired to three stores:
//   - ini: legacy source (config.ini) — read-only source, deleted/renamed after run
//   - net: networking destination (config.properties) — written if any net entry migrated
//   - kv:  application destination (Consul KV) — written per-entry; also read
//     and deleted per-move for ApplicationKVMoves
type Runner struct {
	ini     *iniStore
	net     *propertiesStore
	kv      *consulKvStore
	setName string // selected migration set (e.g. "ce", "advanced")
}

// HasApplicationWork returns true if the runner's selected set has any Vn
// migration registered (every Migration carries at least one ApplicationKVMove
// — validated at RegisterInSet time — so their mere registration always means
// Consul work, regardless of the ini), OR the set's Bootstrap (if any) has an
// application entry whose old key is present in the legacy ini.  This is used
// by --setup to decide whether SETUP_CONSUL_TOKEN is required before any
// modification is made.
// It must be consulted BEFORE Run() — the token gate is enforced only by call ordering in RunSetup.
func (r *Runner) HasApplicationWork() bool {
	if len(orderedSet(r.setName)) > 0 {
		return true
	}
	b, ok := bootstrapFor(r.setName)
	if !ok || r.ini.isAbsent() {
		return false
	}
	for oldKey := range b.ApplicationEntries {
		if _, ok := r.ini.get(oldKey); ok {
			return true
		}
	}
	return false
}

// Paths holds the injectable file paths, consul URL, and selected migration
// set name, for testing.
type Paths struct {
	IniPath     string
	PropsPath   string
	ConsulURL   string
	ConsulToken string
	// MigrationSet names the set of migrations to run (e.g. "ce", "advanced").
	// An unknown or empty set name results in zero migrations being run.
	MigrationSet string
}

// NewRunner builds a Runner wired to the given paths and consul URL.
func NewRunner(p Paths) (*Runner, error) {
	ini, err := newIniStore(p.IniPath)
	if err != nil {
		return nil, err
	}
	net, err := newPropertiesStore(p.PropsPath)
	if err != nil {
		return nil, err
	}
	kv := newConsulKvStore(p.ConsulURL, p.ConsulToken)
	return &Runner{ini: ini, net: net, kv: kv, setName: p.MigrationSet}, nil
}

// Run executes the runner's selected set: first the set's Bootstrap (if
// registered), then the Migration series in version-ascending order.
//
// Output mirrors ConfigMigrationRunner:
//
//	Config migration: N migration(s) found.
//	  V1__Name: networking n/m, application j/k migrated
//
// Per-entry errors are WARNING'd to stderr; the old key is NOT deleted on
// error so a re-run can retry.  Per-migration class failures are warned and
// skipped.  The networking properties file is saved only if at least one net
// entry migrated.  The ini store is always saved (or renamed) at the end if
// the ini was not absent.
func (r *Runner) Run() {
	bootstrap, hasBootstrap := bootstrapFor(r.setName)
	migrations := orderedSet(r.setName)

	total := len(migrations)
	if hasBootstrap {
		total++
	}
	if total == 0 {
		fmt.Println("Config migration: no migrations found.")
		return
	}
	fmt.Printf("Config migration: %d migration(s) found.\n", total)

	if hasBootstrap {
		netMigrated, appMigrated := r.runBootstrap(bootstrap)
		totalNet := len(bootstrap.NetworkingEntries)
		totalApp := len(bootstrap.ApplicationEntries) + len(bootstrap.DropEntries)
		fmt.Printf("  %s: networking %d/%d, application %d/%d migrated\n",
			bootstrap.Name, netMigrated, totalNet, appMigrated, totalApp)
	}

	for _, m := range migrations {
		appMigrated := r.runApplicationKVMoves(m)
		totalApp := len(m.ApplicationKVMoves)
		fmt.Printf("  %s: networking %d/%d, application %d/%d migrated\n",
			m.Name, 0, 0, appMigrated, totalApp)
	}

	// Save config.properties only if at least one networking entry actually
	// called Set() on the properties store (not just successfully ran).
	if r.net.dirty {
		if err := r.net.Save(); err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: cannot save config.properties: %v\n", err)
		}
	}

	if !r.ini.isAbsent() {
		if err := r.ini.save(); err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: cannot save config.ini: %v\n", err)
		}
	}
}

// runBootstrap runs the set's one-time ini→KV bootstrap: networking,
// application, and drop entries. It returns (netMigrated, appMigrated).
// Per-entry errors are logged as warnings; the entry's old key is NOT deleted.
func (r *Runner) runBootstrap(b Bootstrap) (int, int) {
	netMigrated := r.runNetworkingEntries(b)
	appMigrated := r.runApplicationEntries(b)
	appMigrated += r.runDropEntries(b)
	return netMigrated, appMigrated
}

func (r *Runner) runNetworkingEntries(b Bootstrap) int {
	if r.ini.isAbsent() {
		return 0
	}
	migrated := 0
	for oldKey, fn := range b.NetworkingEntries {
		val, ok := r.ini.get(oldKey)
		if !ok {
			continue
		}
		if err := fn(oldKey, val, r.net); err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: %s networking %q: %v\n", b.Name, oldKey, err)
			continue
		}
		r.ini.remove(oldKey)
		migrated++
	}
	return migrated
}

func (r *Runner) runApplicationEntries(b Bootstrap) int {
	if r.ini.isAbsent() {
		return 0
	}
	migrated := 0
	for oldKey, fn := range b.ApplicationEntries {
		val, ok := r.ini.get(oldKey)
		if !ok {
			continue
		}
		if err := fn(oldKey, val, r.kv); err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: %s application %q: %v\n", b.Name, oldKey, err)
			continue
		}
		r.ini.remove(oldKey)
		migrated++
	}
	return migrated
}

// runApplicationKVMoves processes Migration.ApplicationKVMoves in declaration
// order.  Moves read from Consul KV itself (NOT from the legacy ini), so they
// run even when the ini is absent.
//
// Per move:
//   - Get(OldPath) absent → skip (nothing to migrate; makes moves idempotent).
//   - Get(NewPath) present → skip ENTIRELY (never clobber an operator's
//     new-style value; the old key is left untouched as a harmless leftover).
//   - Transform error (nil Transform = identity) → WARNING with path and
//     reason, skip, continue — a bad operator value never fails the setup.
//   - Get/Set errors → WARNING, skip, continue; the old key is NOT deleted so
//     a re-run can retry (same semantics as application entry failures).
//   - Set succeeds but Delete(OldPath) fails → WARNING (stale old key left
//     behind, harmless); the move still counts as migrated — no rollback.
func (r *Runner) runApplicationKVMoves(m Migration) int {
	migrated := 0
	for _, mv := range m.ApplicationKVMoves {
		oldValue, oldExists, err := r.kv.Get(mv.OldPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: %s kv-move %q: %v\n", m.Name, mv.OldPath, err)
			continue
		}
		if !oldExists {
			continue
		}
		_, newExists, err := r.kv.Get(mv.NewPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: %s kv-move %q: %v\n", m.Name, mv.NewPath, err)
			continue
		}
		if newExists {
			continue
		}
		newValue := oldValue
		if mv.Transform != nil {
			newValue, err = mv.Transform(oldValue)
			if err != nil {
				// Deliberately do NOT echo the value: this is a generic facility
				// and setup stderr lands in logs — a Transform on a sensitive key
				// must not leak it.
				fmt.Fprintf(os.Stderr, "  WARNING: %s kv-move %q: transform: %v\n", m.Name, mv.OldPath, err)
				continue
			}
		}
		if err := r.kv.Set(mv.NewPath, newValue); err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: %s kv-move %q: %v\n", m.Name, mv.NewPath, err)
			continue
		}
		if err := r.kv.Delete(mv.OldPath); err != nil {
			fmt.Fprintf(os.Stderr, "  WARNING: %s kv-move %q: delete old key: %v (stale old key left behind)\n",
				m.Name, mv.OldPath, err)
		}
		migrated++
	}
	return migrated
}

func (r *Runner) runDropEntries(b Bootstrap) int {
	if r.ini.isAbsent() {
		return 0
	}
	dropped := 0
	for _, oldKey := range b.DropEntries {
		if _, ok := r.ini.get(oldKey); !ok {
			continue
		}
		r.ini.remove(oldKey)
		dropped++
	}
	return dropped
}
