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
	// foreign ARRAY lines outside the block are kept
	out = stripBlock("DEVICE partitions\nARRAY /dev/md1 metadata=1.2 UUID=2\n")
	if !strings.Contains(out, "ARRAY /dev/md1") || !strings.HasPrefix(out, "DEVICE partitions") {
		t.Fatalf("got %q", out)
	}
	if arrayUUID("ARRAY /dev/md/x metadata=1.2 name=x UUID=AB:cd") != "ab:cd" {
		t.Fatal("arrayUUID failed")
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

const sampleDetail = `/dev/md127:
           Version : 1.2
     Creation Time : Fri Dec 12 12:00:00 2026
        Raid Level : raid5
        Array Size : 7813772288 (7.28 TiB 8.00 TB)
     Used Dev Size : 3906886144 (3.64 TiB 4.00 TB)
      Raid Devices : 3
     Total Devices : 4
       Persistence : Superblock is persistent

     Intent Bitmap : Internal

       Update Time : Fri Dec 12 12:30:00 2026
             State : clean, degraded, recovering
    Active Devices : 2
   Working Devices : 3
    Failed Devices : 1
     Spare Devices : 1

            Layout : left-symmetric
        Chunk Size : 512K

Consistency Policy : bitmap

    Rebuild Status : 12% complete

              Name : any:backup
              UUID : 7d3d3f1a:8c2b4e5f:1a2b3c4d:5e6f7a8b
            Events : 42

    Number   Major   Minor   RaidDevice State
       0       8       16        0      active sync   /dev/sdb
       1       8       32        1      active sync   /dev/sdc
       3       8       64        2      spare rebuilding   /dev/sde

       2       8       48        -      faulty   /dev/sdd
`

func TestParseDetail(t *testing.T) {
	var a Array
	parseDetail(sampleDetail, &a)
	if a.Level != "raid5" || a.Label != "backup" || !a.Degraded || a.UUID != "7d3d3f1a:8c2b4e5f:1a2b3c4d:5e6f7a8b" {
		t.Fatalf("header parsing wrong: %+v", a)
	}
	if len(a.Devices) != 4 {
		t.Fatalf("want 4 members, got %d: %+v", len(a.Devices), a.Devices)
	}
	if a.Devices[0].Path != "/dev/sdb" || a.Devices[0].State != "active sync" {
		t.Errorf("member 0 wrong: %+v", a.Devices[0])
	}
	if a.Devices[2].State != "spare rebuilding" || a.Devices[3].State != "faulty" || a.Devices[3].Path != "/dev/sdd" {
		t.Errorf("members wrong: %+v", a.Devices)
	}
}
