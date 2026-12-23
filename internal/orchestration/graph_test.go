package orchestration

import (
	"slices"
	"testing"

	"github.com/kobe148/kea-agent/agent"
)

func TestOrderAndGate(t *testing.T) {
	spec := Spec{Tasks: []Task{
		{Name: "join", Needs: []string{"first", "second"}},
		{Name: "first", Needs: []string{"start"}},
		{Name: "start"}, {Name: "second", Needs: []string{"start"}},
	}}
	ordered, err := spec.Order()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, task := range ordered {
		names = append(names, task.Name)
	}
	if !slices.Equal(names, []string{"start", "second", "first", "join"}) {
		t.Fatal(names)
	}
	states := map[string]agent.Status{"first": agent.Approval, "second": agent.Done}
	if Gate(ordered[3].Needs, states) != Blocked {
		t.Fatal("passed an approval")
	}
	states["second"] = agent.Cancelled
	if Gate(ordered[3].Needs, states) != agent.Review {
		t.Fatal("masked a cancellation")
	}
	states["first"], states["second"] = agent.Done, agent.Done
	if Gate(ordered[3].Needs, states) != agent.Ready {
		t.Fatal("join stalled")
	}
}

func TestRejectAmbiguousGraphs(t *testing.T) {
	for _, tasks := range [][]Task{
		nil, make([]Task, MaxTasks+1), {{Name: "../foo"}}, {{Name: "a"}, {Name: "a"}},
		{{Name: "a", Needs: []string{"b"}}, {Name: "b", Needs: []string{"a"}}},
		{{Name: "a"}, {Name: "b", Needs: []string{"x"}}},
		{{Name: "a"}, {Name: "b", Needs: []string{"b"}}},
		{{Name: "a"}, {Name: "b"}, {Name: "c", Needs: []string{"a", "a"}}},
		{{Name: "x", Input: agent.Input{Thread: "shared"}}},
		{{Name: "a"}, {Name: "b", Needs: []string{"c"}}, {Name: "c", Needs: []string{"b"}}},
	} {
		if _, err := (Spec{Tasks: tasks}).Order(); err == nil {
			t.Fatal(tasks)
		}
	}
}
