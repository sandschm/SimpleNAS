package nfs

import (
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	out := Render([]Export{
		{Path: "/media/simplenas/my disk/data", Clients: []Client{{Host: "192.168.1.0/24", ReadWrite: true}, {Host: "10.0.0.5"}}},
		{Path: "/srv/empty"},
	})
	if !strings.Contains(out, `"/media/simplenas/my disk/data" 192.168.1.0/24(rw,sync,no_subtree_check,root_squash,insecure,sec=sys) 10.0.0.5(ro,`) {
		t.Fatalf("unexpected output:\n%s", out)
	}
	if strings.Contains(out, "/srv/empty") {
		t.Fatal("export without clients must be skipped")
	}
}
