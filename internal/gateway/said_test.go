package gateway

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// A message from the person that quotes Pinky's reply keeps the passages
// apart from their words: on the step, in its Args and, read back, in the
// history. Its Text reads right for a client that leaves Quotes out.
func TestPersonSaidQuoting(t *testing.T) {
	ctx := context.Background()
	g, _ := newTestGateway(t, func(o *Options) { o.DataDir = t.TempDir() })
	if err := g.PersonSaidQuoting("pixel", "Why?", []string{"Battery at 12%."}); err != ErrNoTask {
		t.Fatalf("with no task: %v", err)
	}
	s := g.OpenSession(AgentInfo{Name: "Pinky", Client: "pinky test", Trusted: true, Pilot: true})
	t.Cleanup(s.Close)
	mustStatus(t, s.Connect(ctx, ConnectRequest{Task: "Check the battery"}), StatusSettled)
	for _, m := range []struct {
		text   string
		quotes []string
	}{
		{" ", []string{" ", ""}}, // nothing: no step
		{"Why so low?", []string{"  Battery at 12%.  ", " "}},
		{"  ", []string{"Wi-Fi is off.", "Battery at 12%."}},
		{"Thanks", nil},
	} {
		if err := g.PersonSaidQuoting("pixel", m.text, m.quotes); err != nil {
			t.Fatal(err)
		}
	}
	type said struct {
		Text   string
		Quotes []string
	}
	want := []said{
		{"You said: “Why so low?”", []string{"Battery at 12%."}},
		{"You quoted Pinky's reply", []string{"Wi-Fi is off.", "Battery at 12%."}},
		{"You said: “Thanks”", nil},
	}
	check := func(where string, steps []StepView) {
		t.Helper()
		var got []said
		for _, st := range steps {
			if st.Tool == PersonStep {
				got = append(got, said{st.Text, st.Quotes})
				var args struct {
					Text   string   `json:"text"`
					Quotes []string `json:"quotes"`
				}
				if err := json.Unmarshal([]byte(st.Args), &args); err != nil || !slices.Equal(args.Quotes, st.Quotes) {
					t.Errorf("%s: args %s, quotes %q", where, st.Args, st.Quotes)
				}
			} else if st.Quotes != nil {
				t.Errorf("%s: quotes on %s", where, st.Tool)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %+v", where, got)
		}
		for i := range want {
			if got[i].Text != want[i].Text || !slices.Equal(got[i].Quotes, want[i].Quotes) {
				t.Errorf("%s: step %d is %+v, want %+v", where, i, got[i], want[i])
			}
		}
	}
	tasks := g.Tasks()
	if len(tasks) != 1 {
		t.Fatalf("tasks: %+v", tasks)
	}
	check("card", tasks[0].Steps)
	mustStatus(t, s.Release(ctx, ReleaseRequest{Outcome: "done", Summary: "Checked."}), StatusSettled)
	g.Flush()
	h, err := g.History(ctx, HistoryQuery{Limit: 1})
	if err != nil || len(h) != 1 {
		t.Fatalf("history: %+v, %v", h, err)
	}
	check("history", h[0].Steps)
}
