package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

func liveSnapshot() Snapshot {
	controller := domain.LogicalSessionID("ls-1")
	active := "t-gate"
	return Snapshot{
		Session: &domain.Session{
			Version:  1,
			Name:     "Убежище 76",
			Facility: &domain.Facility{Revision: 7},
		},
		Document:          3,
		SessionRevision:   12,
		AuthoringRevision: 5,
		Coordination: &domain.MasterCoordinationState{
			Revision: 40,
			Roster: []domain.MasterRosterEntry{
				{ID: "c-2", Name: "Ирма", Intelligence: 6},
				{ID: "c-1", Name: "Нора", Intelligence: 8, HackerPerkAvailable: true},
			},
			Sessions: []domain.MasterSessionEntry{
				{ID: "ls-1", Connected: true, Character: &domain.PlayerCharacter{ID: "c-1", Name: "Нора"}},
				{ID: "ls-2", Connected: true, Character: &domain.PlayerCharacter{ID: "c-2", Name: "Ирма"}},
			},
			Broadcast: &domain.MasterBroadcastState{
				ID:                  "b-1",
				ControllerSessionID: &controller,
				ActiveTerminalID:    &active,
			},
		},
		PuzzleID: "hack-1",
	}
}

func TestSnapshotDerivedValues(t *testing.T) {
	snapshot := liveSnapshot()

	assert.Equal(t, uint64(7), snapshot.FacilityRevision())
	assert.Equal(t, uint64(40), snapshot.CoordinationRevision())
	assert.Equal(t, domain.BroadcastID("b-1"), snapshot.BroadcastID())
	assert.True(t, snapshot.Broadcasting())
	assert.Equal(t, "t-gate", snapshot.ActiveTerminalID())
	assert.Equal(t, domain.LogicalSessionID("ls-1"), snapshot.ControllerSessionID())

	want := &agentv1.Revisions{
		SessionRevision:      12,
		AuthoringRevision:    5,
		FacilityRevision:     7,
		CoordinationRevision: 40,
		BroadcastId:          "b-1",
		RosterDigest:         snapshot.RosterDigest(),
		Document:             3,
	}
	assert.Empty(t, cmp.Diff(want, snapshot.Revisions(), protocmp.Transform()))
}

func TestSnapshotWithoutSessionOrCoordination(t *testing.T) {
	var snapshot Snapshot

	assert.Zero(t, snapshot.FacilityRevision())
	assert.Zero(t, snapshot.CoordinationRevision())
	assert.Empty(t, snapshot.BroadcastID())
	assert.False(t, snapshot.Broadcasting())
	assert.Empty(t, snapshot.ActiveTerminalID())
	assert.Empty(t, snapshot.ControllerSessionID())
	assert.Equal(t, emptyRosterDigest(), snapshot.RosterDigest())
}

func emptyRosterDigest() string {
	sum := sha256.Sum256([]byte("[]"))
	return hex.EncodeToString(sum[:])
}

func TestRosterDigest(t *testing.T) {
	base := liveSnapshot()
	digest := base.RosterDigest()

	t.Run("canonical encoding of the sorted entries", func(t *testing.T) {
		sum := sha256.Sum256([]byte(`[{"id":"c-1","name":"Нора","int":8,"perk":true},{"id":"c-2","name":"Ирма","int":6,"perk":false}]`))
		assert.Equal(t, hex.EncodeToString(sum[:]), digest)
	})

	unchanged := map[string]func(*domain.MasterCoordinationState){
		"roster order": func(state *domain.MasterCoordinationState) {
			state.Roster[0], state.Roster[1] = state.Roster[1], state.Roster[0]
		},
		"claims": func(state *domain.MasterCoordinationState) {
			claimant := domain.LogicalSessionID("ls-1")
			state.Roster[1].ClaimedBySessionID = &claimant
		},
		"coordination revision": func(state *domain.MasterCoordinationState) { state.Revision++ },
	}
	for name, mutate := range unchanged {
		t.Run(name+" leaves the digest", func(t *testing.T) {
			snapshot := liveSnapshot()
			mutate(snapshot.Coordination)
			assert.Equal(t, digest, snapshot.RosterDigest())
		})
	}

	changed := map[string]func(*domain.MasterCoordinationState){
		"name":         func(state *domain.MasterCoordinationState) { state.Roster[0].Name = "Ирма Кей" },
		"intelligence": func(state *domain.MasterCoordinationState) { state.Roster[0].Intelligence = 7 },
		"perk":         func(state *domain.MasterCoordinationState) { state.Roster[0].HackerPerkAvailable = true },
		"added entry": func(state *domain.MasterCoordinationState) {
			state.Roster = append(state.Roster, domain.MasterRosterEntry{ID: "c-3", Name: "Сэм", Intelligence: 5})
		},
	}
	for name, mutate := range changed {
		t.Run(name+" changes the digest", func(t *testing.T) {
			snapshot := liveSnapshot()
			mutate(snapshot.Coordination)
			assert.NotEqual(t, digest, snapshot.RosterDigest())
		})
	}
}

func TestNewID(t *testing.T) {
	random := &fakeRandom{}
	format := regexp.MustCompile(`^t_[a-z2-7]{26}$`)

	first, err := newID(random, "t_")
	require.NoError(t, err)
	second, err := newID(random, "t_")
	require.NoError(t, err)

	assert.Regexp(t, format, first)
	assert.Regexp(t, format, second)
	assert.NotEqual(t, first, second)
}
