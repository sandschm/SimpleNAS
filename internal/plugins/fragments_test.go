package plugins

import (
	"reflect"
	"testing"
)

func TestSanitizeSMB(t *testing.T) {
	ok, rejected := SanitizeSMB([]string{
		"vfs objects = virusfilter",
		"  Virusfilter:Scanner = clamav ",
		"virusfilter:socket path = /var/run/clamav/clamd.ctl",
		"",
		"path = /etc",           // protected
		"include = /etc/passwd", // protected
		"Read Only = no",        // protected (case-insensitive)
		"[homes]",               // section
		"# comment",             // comment
		"nokey",                 // no '='
		"vfs objects = recycle", // duplicate key
		"bad\tkey = x",          // control char
		"force user = root",     // protected
		"virusfilter:infected file action = quarantine",
	})
	wantOK := []string{
		"vfs objects = virusfilter",
		"virusfilter:scanner = clamav",
		"virusfilter:socket path = /var/run/clamav/clamd.ctl",
		"virusfilter:infected file action = quarantine",
	}
	if !reflect.DeepEqual(ok, wantOK) {
		t.Errorf("ok = %q", ok)
	}
	if len(rejected) != 9 {
		t.Errorf("rejected %d: %q", len(rejected), rejected)
	}
	long := make([]byte, 600)
	for i := range long {
		long[i] = 'a'
	}
	if ok, rej := SanitizeSMB([]string{"k = " + string(long)}); len(ok) != 0 || len(rej) != 1 {
		t.Error("long line must be rejected")
	}
	if ok, rej := SanitizeSMB(nil); ok != nil || rej != nil {
		t.Error("nil in, nil out")
	}
}
