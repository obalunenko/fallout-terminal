package agent

import (
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
)

var (
	publicHackStateName        = (&playerv1.PublicHackState{}).ProtoReflect().Descriptor().FullName()
	controllerPresentationName = (&playerv1.ControllerTerminalPresentation{}).ProtoReflect().Descriptor().FullName()

	// hackingCarriers caches carriesHacking by message name.
	hackingCarriers sync.Map
)

// redactHacking removes, at every depth of m, what the Overseer never sees of
// a hacking puzzle (FR-012). A player view App returns, such as the views of
// App.PreviewFacility, carries the players' whole puzzle: the board with its
// candidate words, the guess log with each likeness and, once solved, the
// answer, and the bracket patterns. Each hacking state keeps only the
// counters the Overseer shows: the level, the attempts, and whether the
// puzzle is solved or locked out. A controller presentation loses the board
// position the controller points at. Every result passes through here, so
// no tool can carry the puzzle.
//
// It visits only the fields whose type can hold a puzzle, and leaves every
// other part of m untouched.
func redactHacking(m protoreflect.Message) {
	switch m.Descriptor().FullName() {
	case publicHackStateName:
		hack := m.Interface().(*playerv1.PublicHackState)
		counters := &playerv1.PublicHackState{
			Level: hack.GetLevel(), AttemptsMax: hack.GetAttemptsMax(), AttemptsLeft: hack.GetAttemptsLeft(),
			Solved: hack.GetSolved(), Failed: hack.GetFailed(),
		}
		proto.Reset(hack)
		proto.Merge(hack, counters)
		return
	case controllerPresentationName:
		presentation := m.Interface().(*playerv1.ControllerTerminalPresentation)
		if presentation.GetHacking() != nil {
			presentation.Presentation = nil
		}
		return
	}
	fields := m.Descriptor().Fields()
	for index := range fields.Len() {
		fd := fields.Get(index)
		held := fd.Message()
		if fd.IsMap() {
			held = fd.MapValue().Message()
		}
		if held == nil || !carriesHacking(held) || !m.Has(fd) {
			continue
		}
		value := m.Get(fd)
		switch {
		case fd.IsMap():
			value.Map().Range(func(_ protoreflect.MapKey, entry protoreflect.Value) bool {
				redactHacking(entry.Message())
				return true
			})
		case fd.IsList():
			list := value.List()
			for item := range list.Len() {
				redactHacking(list.Get(item).Message())
			}
		default:
			redactHacking(value.Message())
		}
	}
}

// carriesHacking reports whether a message of type md can hold a hacking
// state or a controller presentation, at any depth.
func carriesHacking(md protoreflect.MessageDescriptor) bool {
	if cached, ok := hackingCarriers.Load(md.FullName()); ok {
		return cached.(bool)
	}
	carries := reachesHacking(md, make(map[protoreflect.FullName]bool))
	hackingCarriers.Store(md.FullName(), carries)
	return carries
}

// reachesHacking is carriesHacking without the cache. visited breaks the
// cycles of recursive messages: a message already on the way is explored
// there.
func reachesHacking(md protoreflect.MessageDescriptor, visited map[protoreflect.FullName]bool) bool {
	switch md.FullName() {
	case publicHackStateName, controllerPresentationName:
		return true
	}
	if visited[md.FullName()] {
		return false
	}
	visited[md.FullName()] = true
	fields := md.Fields()
	for index := range fields.Len() {
		fd := fields.Get(index)
		held := fd.Message()
		if fd.IsMap() {
			held = fd.MapValue().Message()
		}
		if held != nil && reachesHacking(held, visited) {
			return true
		}
	}
	return false
}
