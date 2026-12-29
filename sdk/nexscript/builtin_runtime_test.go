package nexscript

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zhangsen0/nexpanel/internal/errs"
	"github.com/zhangsen0/nexpanel/internal/plugin/nvm"
)

// TestFileManagerForwardsBrokerArgs pins the argument contract between the
// builtin file-manager plugin and the core capability broker. The broker reads
// a required "path" before dispatching every filesystem operation, so rename
// must forward the old path under both "path" and "old_path". High-risk
// operations must also preserve confirmation flags.
func TestFileManagerForwardsBrokerArgs(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(), "builtin-plugins", "file-manager", "module.nvm"))
	if err != nil {
		t.Fatalf("read module: %v", err)
	}
	mod, err := nvm.Decode(raw)
	if err != nil {
		t.Fatalf("decode module: %v", err)
	}
	if verr := nvm.Validate(mod); verr != nil {
		t.Fatalf("module invalid: %v", verr)
	}
	cases := []struct {
		fn   string
		args map[string]any
		cap  string
		op   string
		want map[string]any
	}{
		{
			fn:   "rename",
			args: map[string]any{"old_path": "/tmp/a", "new_path": "/tmp/b"},
			cap:  "filesystem.rename", op: "rename",
			want: map[string]any{"path": "/tmp/a", "old_path": "/tmp/a", "new_path": "/tmp/b"},
		},
		{
			fn:   "delete",
			args: map[string]any{"path": "/tmp/dir", "recursive": true, "confirm": true},
			cap:  "filesystem.delete", op: "delete",
			want: map[string]any{"path": "/tmp/dir", "recursive": true, "confirm": true},
		},
		{
			fn:   "write",
			args: map[string]any{"path": "/tmp/f", "mode": 420, "data_base64": "aGk="},
			cap:  "filesystem.write", op: "write",
			want: map[string]any{"path": "/tmp/f", "mode": int64(420), "data_base64": "aGk="},
		},
		{
			fn:   "read",
			args: map[string]any{"path": "/tmp/f", "offset": 0, "length": 10},
			cap:  "filesystem.read", op: "read",
			want: map[string]any{"path": "/tmp/f", "offset": int64(0), "length": int64(10)},
		},
		{
			fn:   "mkdir",
			args: map[string]any{"path": "/tmp/newdir", "mode": 493},
			cap:  "filesystem.mkdir", op: "mkdir",
			want: map[string]any{"path": "/tmp/newdir", "mode": int64(493)},
		},
		{
			fn:   "list",
			args: map[string]any{"path": "/"},
			cap:  "filesystem.list", op: "list",
			want: map[string]any{"path": "/"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.fn, func(t *testing.T) {
			var gotCap, gotOp string
			var gotArgs map[string]any
			host := func(ctx context.Context, name string, args []nvm.Value) (nvm.Value, *errs.Error) {
				if name != "panel.core.invoke" || len(args) != 3 {
					return nvm.Null(), errs.New(errs.PluginRuntimeError, "unexpected host call")
				}
				gotCap, gotOp = args[0].Str, args[1].Str
				gotArgs = map[string]any{}
				for k, v := range args[2].Map {
					gotArgs[k] = v.Interface()
				}
				return nvm.FromInterface(map[string]any{"ok": true}), nil
			}
			vm, err := nvm.New(mod, nvm.DefaultLimits(), host)
			if err != nil {
				t.Fatalf("new vm: %v", err)
			}
			if _, verr := vm.Call(context.Background(), tc.fn, []nvm.Value{nvm.FromInterface(tc.args)}); verr != nil {
				t.Fatalf("call: %v", verr)
			}
			if gotCap != tc.cap || gotOp != tc.op {
				t.Fatalf("host call = %s/%s, want %s/%s", gotCap, gotOp, tc.cap, tc.op)
			}
			for key, want := range tc.want {
				got, ok := gotArgs[key]
				if !ok || !reflect.DeepEqual(got, want) {
					t.Fatalf("forwarded arg %q = %#v (present=%t), want %#v; all args: %#v", key, got, ok, want, gotArgs)
				}
			}
		})
	}
}
