package linuxhost

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type tartFixture struct {
	Meter
	home    string
	warming *bool
}

func (f tartFixture) TartOwners(_ context.Context, starting bool) (map[string]int, error) {
	data, err := os.ReadFile(filepath.Join(f.home, "owner"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if starting && f.warming != nil && *f.warming {
		*f.warming = false
		return nil, ErrTartSampleWarming
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return map[string]int{"lane": pid}, err
}

// These flags are all that keeps a job off the host, its peers and the LAN, and
// they share no directory with it.
func TestTartGuestIsIsolated(t *testing.T) {
	want := []string{"/opt/bin/tart", "run", "lane", "--no-graphics", "--no-audio", "--no-clipboard", "--net-softnet",
		"--net-softnet-block=@host,@peers,0.0.0.0/8,10.0.0.0/8,100.64.0.0/10,127.0.0.0/8,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,224.0.0.0/4,240.0.0.0/4,out proto tcp port 53,out proto udp port 53,in 0.0.0.0/0",
		"--net-softnet-allow=out proto tcp 1.1.1.1/32 port 53,out proto udp 1.1.1.1/32 port 53,out proto tcp 9.9.9.9/32 port 53,out proto udp 9.9.9.9/32 port 53"}
	if got := TartCommand("/opt/bin/tart", "lane").Args; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestTartOneJob(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	mustOK := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mustOK(err)
	t.Setenv("TART_HOME", home)
	mustOK(os.MkdirAll(filepath.Join(home, "vms", "clean"), 0700))
	path := filepath.Join(home, "tart")
	mustOK(os.WriteFile(path, []byte(`#!/bin/sh
set -eu
cd "$TART_HOME"
case "$1" in
 clone) mkdir vms/lane && touch vms/lane/disk.img ;;
 get) echo '{"OS":"linux","State":"stopped","CPU":2,"Memory":4096,"Running":false}' ;;
 run)
   case "$*" in *"--net-softnet --net-softnet-block=@host,@peers,"*) ;; *) exit 1 ;; esac
   trap 'rm -f owner; exit 0' INT
   echo $$ > owner
   while true; do sleep 0.1; done ;;
 exec)
   test -f owner
   if [ "$2" = "-i" ]; then
     test "$#" = 4 && test "$3" = lane && test "$4" = /usr/local/libexec/zerobill-handoff && cat > received
   fi ;;
 delete) test "$2" = lane && rm vms/lane/disk.img && rmdir vms/lane ;;
 *) exit 1 ;;
esac
`), 0700))
	s := Slot{Instance: "lane", CPUs: 2, MemoryMiB: 4096}
	warming := true
	b := tartBackend{cfg: Tart{Home: home, Base: "clean", Path: path}, run: Exec, slots: []Slot{s}, meter: tartFixture{home: home, warming: &warming}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func() {
		if v, ok := b.children.Load("lane"); ok {
			_ = v.(*tartChild).process.Kill()
		}
	}()
	mustOK(b.prepare(ctx, s))
	c, err := b.check(ctx, s.Instance, true)
	mustOK(err)
	mustOK(os.WriteFile(filepath.Join(home, "owner"), []byte("1"), 0600))
	if b.launch(ctx, s, "", []byte("wrong")) == nil {
		t.Fatal("handed off after VM replacement")
	}
	if _, err := os.Stat(filepath.Join(home, "received")); !os.IsNotExist(err) {
		t.Fatal("input reached wrong guest")
	}
	mustOK(os.WriteFile(filepath.Join(home, "owner"), []byte(strconv.Itoa(c.pid)), 0600))
	mustOK(b.launch(ctx, s, "", []byte("dummy")))
	data, err := os.ReadFile(filepath.Join(home, "received"))
	mustOK(err)
	if string(data) != "dummy" {
		t.Fatal("missing stdin")
	}
	if b.discard(ctx, s) == nil {
		t.Fatal("discarded live guest")
	}
	mustOK(b.stop(ctx, s))
	select {
	case <-c.done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	restarted := tartBackend{cfg: b.cfg, run: b.run, slots: b.slots, meter: b.meter}
	if restarted.discard(ctx, s) == nil {
		t.Fatal("discarded another process's clone")
	}
	mustOK(b.discard(ctx, s))
	mustOK(restarted.discard(ctx, s))
}
