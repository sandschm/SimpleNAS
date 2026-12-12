package docker

import (
	"encoding/binary"
	"testing"
)

func TestDemux(t *testing.T) {
	frame := func(stream byte, s string) []byte {
		h := make([]byte, 8)
		h[0] = stream
		binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
		return append(h, []byte(s)...)
	}
	data := append(frame(1, "hello\n"), frame(2, "err\n")...)
	if got := demux(data); got != "hello\nerr\n" {
		t.Fatalf("got %q", got)
	}
}

func TestProjects(t *testing.T) {
	cs := []Container{
		{Name: "a", Project: "stack", State: "running"},
		{Name: "b", Project: "stack", State: "exited"},
		{Name: "c", State: "running"},
	}
	ps := Projects(cs)
	if len(ps) != 2 || ps[0].Name != "stack" || ps[0].Running != 1 || ps[1].Name != "" {
		t.Fatalf("unexpected %+v", ps)
	}
}
