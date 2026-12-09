package ios

import (
	"fmt"
	"hash/fnv"
	"sync/atomic"
	"time"
)

// settleTracer receives, as they arrive, the phone's signals that settling
// could watch besides the frames: the audit daemon's notifications ("ax"),
// remoteAXService's notifications ("rax-note") and the trees it pushes
// ("rax-tree"), and what the stream lost: video packets ("loss") and the
// frames it dropped for them ("drop"). It also receives the grader's
// verdict on each frame's picture ("pic", picture.go) and why a wait ended
// ("settled"). Only measurements set it (settle_trace_device_test.go);
// unset, it costs one atomic load per event.
type settleTracer func(kind string, at time.Time, detail string)

var settleTrace atomic.Pointer[settleTracer]

// traceSettle hands an event to the tracer, if one is set; detail is only
// worked out then.
func traceSettle(kind string, at time.Time, detail func() string) {
	if f := settleTrace.Load(); f != nil {
		(*f)(kind, at, detail())
	}
}

// auSize is how many bytes annexB makes of an access unit's NAL units.
func auSize(nals [][]byte) int {
	n := 0
	for _, x := range nals {
		n += 4 + len(x)
	}
	return n
}

// treeDigest sums up a pushed tree for a trace: its app, how many elements
// it has, and two hashes, one of what the elements say and one of where
// they are, so that a trace tells a tree whose elements moved from one
// whose text changed without holding any of the text.
func treeDigest(els []raxElement) string {
	text, place := fnv.New64a(), fnv.New64a()
	for _, e := range els {
		fmt.Fprintf(text, "%s\x00%s\x00%s\x00", e.Label, e.Value, e.ValueText)
		fmt.Fprintf(place, "%.0f,%.0f,%.0f,%.0f;", e.Frame.X, e.Frame.Y, e.Frame.W, e.Frame.H)
	}
	pid := 0
	if len(els) > 0 && els[0].Object != nil {
		pid = els[0].Object.PID
	}
	return fmt.Sprintf("pid %d elements %d text %08x place %08x", pid, len(els), text.Sum64()&0xffffffff, place.Sum64()&0xffffffff)
}
