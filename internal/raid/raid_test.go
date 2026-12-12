package raid

import (
	"strings"
	"testing"
)

func TestStripBlock(t *testing.T) {
	in := "DEVICE partitions\nMAILADDR root\n" + markBegin + "\nARRAY /dev/md0 UUID=1\n" + markEnd + "\n"
	out := stripBlock(in)
	if strings.Contains(out, "ARRAY") || !strings.Contains(out, "MAILADDR root") {
		t.Fatalf("got %q", out)
	}
	out = stripBlock("DEVICE partitions\nARRAY /dev/md1 metadata=1.2 UUID=2\n")
	if strings.Contains(out, "ARRAY") || !strings.HasPrefix(out, "DEVICE partitions") {
		t.Fatalf("got %q", out)
	}
}

func TestMdstatRegex(t *testing.T) {
	m := reMdstat.FindStringSubmatch("md127 : active raid1 sdb[1] sdc[0]")
	if m == nil || m[1] != "md127" || m[3] != "raid1" {
		t.Fatalf("mdstat regex failed: %v", m)
	}
	s := reSync.FindStringSubmatch("      [=>...................]  resync =  7.5% (73216/976630464) finish=12.3min speed=132000K/sec")
	if s == nil || s[1] != "resync" || s[2] != "7.5" || s[4] != "132000K/sec" {
		t.Fatalf("sync regex failed: %v", s)
	}
}

func TestLevelValidation(t *testing.T) {
	if levelMin["5"] != 3 || levelMin["10"] != 4 {
		t.Fatal("level table wrong")
	}
}
