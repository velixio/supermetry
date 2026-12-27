package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/sentryapi"
)

// Random changes of the storages A, B and C, in the order of a seed. What is uploaded is always in
// one of them, and what is deleted is in none in the end, whatever was away in between.
func TestStorageRolesInAnyOrder(t *testing.T) {
	for seed := range uint64(24) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			m := &storageModel{roles: newRoles(t), away: map[string]bool{}, living: map[string]bool{}, erased: map[string]bool{}}
			m.play(rand.New(rand.NewPCG(seed, 1)))
			if t.Failed() {
				t.Logf("what happened:\n%s", strings.Join(m.log, "\n"))
			}
		})
	}
}

var modelStorages = []string{"A", "B", "C"}

type storageModel struct {
	*roles
	away           map[string]bool
	living, erased map[string]bool // checksums of uploads
	old            replay.BlobStore
	oldName        string
	log            []string
}

func (m *storageModel) say(format string, args ...any) {
	m.log = append(m.log, fmt.Sprintf(format, args...)+": "+m.state())
}

func (m *storageModel) exec(sql string, args ...any) {
	m.t.Helper()
	if _, err := m.pool.Exec(m.t.Context(), sql, args...); err != nil {
		m.t.Fatal(err)
	}
}

func modelFile(sum string) string { return "bundles/1/" + sum + "/file" }

func (m *storageModel) setAway(name string, away bool) {
	if m.away[name] == away {
		return
	}
	if away {
		if _, err := os.Stat(m.disk(name).Dir); err != nil {
			return // never used
		}
		m.rename(name, name+"-away")
	} else {
		if err := os.RemoveAll(m.disk(name).Dir); err != nil {
			m.t.Fatal(err)
		}
		m.rename(name+"-away", name)
	}
	m.away[name] = away
}

func (m *storageModel) where(sum string) (in []string) {
	for _, name := range modelStorages {
		dir := name
		if m.away[name] {
			dir += "-away"
		}
		if m.has(dir, modelFile(sum)) {
			in = append(in, name)
		}
	}
	return in
}

func (m *storageModel) resolve(stored replay.StoredStorage) replay.StorageSettings {
	return replay.ResolveStorage(config.ReplayEnv{}, m.root, stored)
}

// trySave is a save that can be refused, as the dashboard does it.
func (m *storageModel) trySave(name string, move bool) {
	next, data := m.disk(name), &store.Store{Pool: m.pool}
	sealed, err := replay.SealStoredStorage(rolesSecret, next)
	if err != nil {
		m.t.Fatal(err)
	}
	save := replay.SavedStorage{Current: m.saved, Next: next, Running: m.resolve(m.disk(m.running)), Resolve: m.resolve, Move: move}
	var saved *replay.StorageSave
	err = store.SetInstanceReplayStorage(m.t.Context(), data, 0, sealed, replay.OldStorageFailure, func(stored store.ReplayStorageState) (store.ReplayStorageSave, error) {
		var err error
		if saved, err = save.Save(rolesSecret, replay.StartState{Move: stored.Move, Left: stored.Left, Used: stored.Used}, m.resolve, time.Now()); err != nil {
			return store.ReplayStorageSave{}, err
		}
		return store.ReplayStorageSave{Move: saved.Move, Left: saved.Left, Notes: saved.Marker}, nil
	})
	if err == nil {
		if err := replay.MarkRunning(m.t.Context(), m.pool, m.store, saved); err != nil {
			m.t.Errorf("mark the storage: %v", err)
		}
		m.saved = next
	}
	m.say("save %s, move %v, %v", name, move, err)
}

// stop is "Stop using the old storage", which the dashboard offers only after the restart.
func (m *storageModel) stop() {
	data, running := &store.Store{Pool: m.pool}, m.resolve(m.disk(m.running))
	move, err := store.InstanceReplayMove(m.t.Context(), data)
	if err != nil {
		m.t.Fatal(err)
	}
	if replay.OldStorageOf(rolesSecret, move, running, m.resolve) == nil {
		return
	}
	if err := store.StopOldReplayStorage(m.t.Context(), data, 0, replay.OldStorageFailure, func(stored store.ReplayStorageState) ([]byte, map[string]any, error) {
		left, err := replay.LeftAfterStop(rolesSecret, stored.Move, stored.Left, running, m.resolve, time.Now())
		return left, map[string]any{}, err
	}); err != nil {
		m.t.Fatal(err)
	}
	m.say("stop")
}

func (m *storageModel) play(rnd *rand.Rand) {
	for step := 0; step < 25 && !m.t.Failed(); step++ {
		sum := strings.Repeat(string("abc"[rnd.IntN(3)]), 40)
		name := modelStorages[rnd.IntN(3)]
		switch rnd.IntN(14) {
		case 0, 1, 2:
			m.trySave(name, rnd.IntN(2) == 0)
		case 3, 4: // a restart needs the disk
			next := filepath.Base(m.saved.Dir)
			m.setAway(next, false)
			m.old, m.oldName = m.store, m.running
			m.start(next)
			m.say("start %s", next)
		case 5:
			m.say("move, %v", m.move())
		case 6:
			if name != m.running {
				m.setAway(name, !m.away[name])
				m.say("%s is away: %v", name, m.away[name])
			}
		case 7:
			if m.living[sum] {
				continue
			}
			m.exec(`insert into app_artifact_bundles(org_id,site_ids,checksum,state) values (1,'{2}',$1,'ok')
				on conflict (org_id,checksum) do update set site_ids='{2}'`, sum)
			putFiles(m.t, m.store, modelFile(sum))
			m.living[sum], m.erased[sum] = true, false
			m.say("upload %s", sum[:1])
		case 8, 9:
			if !m.living[sum] {
				continue
			}
			m.exec(`update app_artifact_bundles set site_ids='{5}' where checksum=$1`, sum)
			err := m.sweep()
			m.living[sum], m.erased[sum] = false, true
			m.say("erase %s, %v", sum[:1], err)
		case 10: // a server that is still running after the start of the next one
			if m.old == nil || m.oldName == m.running || m.away[m.oldName] {
				m.say("sweep, %v", m.sweep())
				continue
			}
			var open bool
			if err := m.pool.QueryRow(m.t.Context(), `select exists(select 1 from app_artifact_bundles where site_ids='{5}')`).Scan(&open); err != nil {
				m.t.Fatal(err)
			}
			if !open {
				m.say("the server before on %s sweeps, %v", m.oldName, sentryapi.SweepErased(m.t.Context(), m.pool, m.old))
			}
		case 11:
			m.stop()
		case 12: // a file that a move leaves
			putFiles(m.t, m.store, movedRecording)
			m.say("a file without an entry")
		case 13:
			m.exec(looksADayAgo)
			m.say("the job of each day, %v", cleanLeftStorages(m.t.Context(), m.pool, m.store, config.ReplayEnv{}, rolesSecret, time.Now()))
		}
		if strings.Contains(m.state(), "?") {
			m.t.Error("a storage waits for an administrator")
		}
		m.check()
	}
	for _, name := range modelStorages {
		m.setAway(name, false)
	}
	var err error
	for range 3 {
		m.start(filepath.Base(m.saved.Dir))
		moved := m.move()
		err = m.sweep()
		m.say("in the end: move, %v; sweep, %v", moved, err)
	}
	if err != nil {
		m.t.Errorf("the last sweep: %v", err)
	}
	m.check()
	for sum, erased := range m.erased {
		if in := m.where(sum); erased && len(in) > 0 {
			m.t.Errorf("the erased file %s is in %q", sum[:1], in)
		}
	}
}

func (m *storageModel) check() {
	for sum, lives := range m.living {
		if lives && len(m.where(sum)) == 0 {
			m.t.Errorf("the living file %s is nowhere", sum[:1])
		}
	}
}
