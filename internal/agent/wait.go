package agent

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const (
	// defaultWaitSeconds is the wait_for_game_event limit when the request
	// names none.
	defaultWaitSeconds = 600
	// nothingHappened is the message of a wait that reached its limit.
	nothingHappened = "ничего не произошло"
	// historyCleared is the message of a BROADCAST_ENDED result.
	historyCleared = "трансляция закончилась, история её действий очищена"
)

// WaitForGameEvent returns the wait_for_game_event handler
// (contracts/agent-tools.md #10). It waits for the first game event of the
// chosen kinds (data-model.md § GameEventKind matching) as an EVENT_WAIT
// long operation: a task for clients with the tasks extension, which a
// 60-second silence cancels, and a synchronous wait of at most 50 seconds
// otherwise, which a disconnect cancels. It ends with the event, the new
// player actions, and the situation after it; at its limit with «ничего не
// произошло» and the current situation; and at once when actions after
// after_sequence already match. after_sequence counts in the broadcast
// broadcast_id names: one read in another broadcast, or with none running,
// counts from the first action, so it never hides the next broadcast's
// actions, and one above 0 without broadcast_id is refused. Every result
// names the broadcast and the sequence the next wait continues after, and
// carries at most one page of actions, with more set when others follow.
// The end of the broadcast ends every wait with BROADCAST_ENDED and a page
// of the broadcast's actions after its cursor, and then clears the history
// (FR-030a). When it comes between waits, or a wait's page left more, the
// next wait naming the ended broadcast ends at once with BROADCAST_ENDED,
// no actions, and the number of actions no result delivered, once. It never
// changes state.
func WaitForGameEvent(overseer Overseer) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.WaitForGameEventRequest)
		if err := checkCursor(request.GetAfterSequence(), request.GetBroadcastId()); err != nil {
			return Reply{}, err
		}
		seconds := request.GetTimeoutSeconds()
		if seconds == 0 {
			seconds = defaultWaitSeconds
		}
		history := call.actions
		history.observe(call.Snapshot)
		broadcastID, cursor := history.cursor(request.AfterSequence, domain.BroadcastID(request.GetBroadcastId()))
		w := newWaiter(request.GetKinds(), cursor, broadcastID, call.Snapshot)
		return LongRunning(LongOperation{
			Kind:  OperationEventWait,
			Limit: time.Duration(seconds) * time.Second,
			Run: func(ctx context.Context, timedOut <-chan struct{}) (proto.Message, error) {
				history.register(w)
				defer history.unregister(w)
				select {
				case <-w.done:
				case <-timedOut:
					// An event that ended the wait as its limit came wins:
					// at the end of a broadcast its actions exist nowhere
					// else once the history clears.
					if history.unregister(w) {
						return &agentv1.GameEventResult{
							Message:           nothingHappened,
							Situation:         buildSituation(overseer, history, overseer.Snapshot()),
							BroadcastId:       string(w.broadcastID),
							NextAfterSequence: w.cursor,
						}, nil
					}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				snapshot := overseer.Snapshot()
				result := &agentv1.GameEventResult{
					Matched:            true,
					Kind:               w.kind,
					Actions:            playerActions(w.entries, snapshot),
					Situation:          buildSituation(overseer, history, snapshot),
					BroadcastId:        string(w.entriesOf),
					NextAfterSequence:  w.next(),
					More:               w.more,
					UndeliveredActions: w.undelivered,
				}
				if w.kind == agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED {
					result.Message = endedMessage(w.undelivered)
				}
				return result, nil
			},
		}), nil
	}
}

// endedMessage is the message of a BROADCAST_ENDED result whose wait
// reported undelivered actions of the ended broadcast that no result
// delivered.
func endedMessage(undelivered uint64) string {
	if undelivered == 0 {
		return historyCleared
	}
	return fmt.Sprintf("%s; действий, которые так и не попали в ответы: %d", historyCleared, undelivered)
}
