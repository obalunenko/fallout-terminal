package control

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// TestRenameCheckIsTheCommandsPrecondition covers the shared rename
// precondition: every refusal of RenameLogicalSession is the *RenameRefusal
// CheckRenameLogicalSession gives for the coordination snapshot the command
// met, with the command's error text, and a rename whose check passes
// applies the name the check returns. A caller that checks a snapshot first
// therefore never asks the GM to confirm a rename the coordinator refuses.
func TestRenameCheckIsTheCommandsPrecondition(t *testing.T) {
	service := New(Config{IDs: &counterIDSource{}, Runtime: &recordingTerminalRuntime{}})
	left := service.CreateSession("left").SessionID
	right := service.CreateSession("right").SessionID
	_, err := service.RenameLogicalSession(left, "TABLET LEFT")
	require.NoError(t, err)
	const ghost = domain.LogicalSessionID("ghost")
	longest := strings.Repeat("ж", MaxFallbackNameRunes)

	refusals := []struct {
		name      string
		sessionID domain.LogicalSessionID
		fallback  string
		want      RenameRefusal
		text      string
	}{
		{
			name: "blank", sessionID: right, fallback: "   ", want: RenameRefusal{Reason: RenameBlankName},
			text: "session fallback name must not be blank",
		},
		{
			name: "too long", sessionID: right, fallback: longest + "ж", want: RenameRefusal{Reason: RenameNameTooLong},
			text: "session fallback name must not exceed 80 characters",
		},
		{
			name: "unknown session", sessionID: ghost, fallback: "TABLET", want: RenameRefusal{Reason: RenameUnknownSession, SessionID: ghost},
			text: `logical session "ghost" does not exist`,
		},
		{
			name: "another player's name", sessionID: right, fallback: "  TABLET LEFT ",
			want: RenameRefusal{Reason: RenameNameInUse, SessionID: left, Name: "TABLET LEFT"},
			text: `session fallback name "TABLET LEFT" is already in use`,
		},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			_, checked := CheckRenameLogicalSession(service.Snapshot(), tt.sessionID, tt.fallback)
			var refusal *RenameRefusal
			assertRejectedCoordinationMutation(t, service, func() error {
				_, err := service.RenameLogicalSession(tt.sessionID, tt.fallback)
				require.ErrorAs(t, err, &refusal, "RenameLogicalSession refuses with a *RenameRefusal")
				return err
			})
			assert.Equal(t, tt.want, *refusal)
			assert.Equal(t, refusal, checked, "the check refuses the state the command met alike")
			assert.EqualError(t, refusal, tt.text, "the coordinator's error text")
		})
	}

	for _, fallback := range []string{" " + longest + " ", "TABLET LEFT"} {
		name, err := CheckRenameLogicalSession(service.Snapshot(), left, fallback)
		require.NoError(t, err, "%q", fallback)
		state, err := service.RenameLogicalSession(left, fallback)
		require.NoError(t, err, "%q", fallback)
		assert.Equal(t, name, masterSession(t, state, left).FallbackName, "the command stores the checked name")
	}
}
