package hostmeter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// vzFixture is a Lima home, whose path has a space, with a Linux guest and a
// macOS guest running and a second Linux lane stopped, and a Tart home beside it
// whose Linux clone runs once addTart lists it. The PIDs are made up, and run
// against the order of the guests.
type vzFixture struct {
	t      *testing.T
	f      *fakeHost
	home   string
	tart   string
	guests []VZGuest
	lstat  func(string) (fs.FileInfo, error)
}

func newVZFixture(t *testing.T) *vzFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v := &vzFixture{t: t, home: filepath.Join(root, "lima home"), tart: filepath.Join(root, "tart home"), lstat: os.Lstat}
	v.must(os.MkdirAll(filepath.Dir(v.tartDisk()), 0o700))
	v.must(os.WriteFile(v.tartDisk(), []byte(clone), 0o600))
	for _, name := range []string{lane1, "apple1", lane2} {
		v.must(os.MkdirAll(filepath.Join(v.home, name), 0o700))
		v.must(os.WriteFile(v.disk(name), []byte(name), 0o600))
	}
	for _, name := range []string{lane1, "apple1"} {
		v.guests = append(v.guests, VZGuest{Instance: name, Dir: filepath.Join(v.home, name), VMType: "vz"})
	}
	v.f = &fakeHost{
		clock:    time.Unix(1_000_000, 0),
		commands: map[string]string{"ps": vzCensus(202, 101), "lsof": v.open(101, "apple1") + v.open(202, lane1)},
		fail:     map[string]error{},
	}
	return v
}

func (v *vzFixture) must(err error) {
	v.t.Helper()
	if err != nil {
		v.t.Fatal(err)
	}
}

func (v *vzFixture) disk(instance string) string { return filepath.Join(v.home, instance, "disk") }

func (v *vzFixture) tartDisk() string { return filepath.Join(v.tart, "vms", clone, "disk.img") }

// addTart starts the Tart clone beside the Lima guests.
func (v *vzFixture) addTart() {
	v.t.Helper()
	v.guests = append(v.guests, VZGuest{Instance: clone, Tart: true})
	v.f.commands["ps"] = vzCensus(303, 202, 101)
	v.f.commands["lsof"] += v.openPath(303, v.tartDisk())
}

// open is lsof's answer for one process holding an instance's disk.
func (v *vzFixture) open(pid int, instance string) string {
	v.t.Helper()
	return v.openPath(pid, v.disk(instance))
}

func (v *vzFixture) openPath(pid int, disk string) string {
	v.t.Helper()
	info, err := os.Lstat(disk)
	v.must(err)
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("p%d\nf5\nD0x%x\ni%d\n", pid, uint64(stat.Dev), stat.Ino)
}

// during changes the host while lsof runs, between the two censuses.
func (v *vzFixture) during(change func()) {
	v.f.onCall = func(program string) {
		if program == "lsof" {
			change()
		}
	}
}

func (v *vzFixture) lsofReplace(old, new string) {
	v.f.commands["lsof"] = strings.Replace(v.f.commands["lsof"], old, new, 1)
}

// linked moves path aside and leaves a symbolic link to it in its place.
func (v *vzFixture) linked(path string) {
	v.must(os.Rename(path, path+".real"))
	v.must(os.Symlink(path+".real", path))
}

func (v *vzFixture) identify() (map[string]int, error) {
	return IdentifyVZGuests(context.Background(), v.f.readers(), v.lstat, v.home, v.tart, v.guests)
}

const clone = "tart-clone"

func vzCensus(pids ...int) string {
	out := "    1 /sbin/launchd\n  900 /Applications/Some App.app/Contents/MacOS/Some App\n"
	for _, pid := range pids {
		out += fmt.Sprintf("%5d %s\n", pid, vzProgram)
	}
	return out
}

func TestVZIdentity(t *testing.T) {
	v := newVZFixture(t)
	found, err := v.identify()
	if err != nil || len(found) != 2 || found[lane1] != 202 || found["apple1"] != 101 {
		t.Fatalf("%v, %v", found, err)
	}
	census := ps + " -axww -o pid= -o comm="
	want := []string{census, lsof + " -nP -a -p 101,202 -FpfDi -- " + v.disk(lane1) + " " + v.disk("apple1"), census}
	if !slices.Equal(v.f.calls, want) {
		t.Fatalf("ran %q", v.f.calls)
	}
}

func TestVZIdentityWithATartClone(t *testing.T) {
	v := newVZFixture(t)
	v.addTart()
	found, err := v.identify()
	if err != nil || len(found) != 3 || found[lane1] != 202 || found["apple1"] != 101 || found[clone] != 303 {
		t.Fatalf("%v, %v", found, err)
	}
	want := lsof + " -nP -a -p 101,202,303 -FpfDi -- " + v.disk(lane1) + " " + v.disk("apple1") + " " + v.tartDisk()
	if !slices.Contains(v.f.calls, want) {
		t.Fatalf("ran %q", v.f.calls)
	}
}

func TestVZIdentityWithNothingRunning(t *testing.T) {
	v := newVZFixture(t)
	v.guests = nil
	v.f.commands = map[string]string{"ps": vzCensus()}
	if found, err := v.identify(); err != nil || len(found) != 0 {
		t.Fatalf("%v, %v", found, err)
	}
	v.f.commands["ps"] = vzCensus(101)
	if _, err := v.identify(); err == nil {
		t.Fatal("a VM process without a running guest passed")
	}
}

func TestVZIdentityFailsClosed(t *testing.T) {
	const (
		count   = "VM processes for"
		changed = "changed during the check"
		report  = "one open disk for each"
		line    = "unreadable lsof line"
		link    = "not a regular file with one link"
		dirLink = "is a link or not a directory"
		outside = "not in the Lima home"
		notName = "not a name in the Tart home"
		onlyOne = "takes a name only"
	)
	// tart lists the clone, then changes the host.
	tart := func(change func(*vzFixture)) func(*vzFixture) {
		return func(v *vzFixture) { v.addTart(); change(v) }
	}
	for name, tc := range map[string]struct {
		change func(*vzFixture)
		want   string
	}{
		// The process census.
		"ps fails":          {func(v *vzFixture) { v.f.fail["ps"] = errors.New("denied") }, "denied"},
		"ps lists nothing":  {func(v *vzFixture) { v.f.commands["ps"] = "" }, "cut off or too long"},
		"ps is cut off":     {func(v *vzFixture) { v.f.commands["ps"] = strings.TrimSuffix(vzCensus(101, 202), "\n") }, "cut off or too long"},
		"ps without a PID":  {func(v *vzFixture) { v.f.commands["ps"] = vzCensus(101, 202) + "/sbin/launchd\n" }, "unreadable ps line"},
		"a PID twice":       {func(v *vzFixture) { v.f.commands["ps"] = vzCensus(101, 101) }, "unreadable ps line"},
		"a VM is missing":   {func(v *vzFixture) { v.f.commands["ps"] = vzCensus(101) }, count},
		"an extra VM":       {func(v *vzFixture) { v.f.commands["ps"] = vzCensus(101, 202, 303) }, count},
		"an unlisted guest": {func(v *vzFixture) { v.guests = v.guests[:1] }, count},
		"a QEMU VM": {func(v *vzFixture) { v.f.commands["ps"] += "  303 /opt/homebrew/bin/qemu-system-aarch64\n" },
			"unrelated VM"},
		"a krunkit VM": {func(v *vzFixture) { v.f.commands["ps"] += "  303 krunkit\n" }, "unrelated VM"},
		"a VM program from elsewhere": {func(v *vzFixture) {
			v.f.commands["ps"] += "  303 /tmp/com.apple.Virtualization.VirtualMachine\n"
		}, "unrelated VM"},

		// Substituted and stale evidence.
		"a VM process is replaced": {func(v *vzFixture) {
			v.during(func() { v.f.commands["ps"] = vzCensus(101, 303) })
		}, "VM processes changed"},
		"a VM process exits": {func(v *vzFixture) {
			v.during(func() { v.f.commands["ps"] = vzCensus(101) })
		}, "VM processes changed"},
		"a VM process appears": {func(v *vzFixture) {
			v.during(func() { v.f.commands["ps"] = vzCensus(101, 202, 303) })
		}, "VM processes changed"},
		"the second census fails": {func(v *vzFixture) {
			v.during(func() { v.f.fail["ps"] = errors.New("denied") })
		}, "denied"},
		"a disk is replaced": {func(v *vzFixture) {
			v.during(func() {
				next := v.disk(lane1) + ".new"
				v.must(os.WriteFile(next, nil, 0o600))
				v.must(os.Rename(next, v.disk(lane1)))
			})
		}, changed},
		"a disk disappears": {func(v *vzFixture) {
			v.during(func() { v.must(os.Remove(v.disk(lane1))) })
		}, changed},
		"lsof names an earlier PID": {func(v *vzFixture) { v.lsofReplace("p101", "p77") }, "twice or unasked"},
		"the check is slow": {func(v *vzFixture) {
			v.during(func() { v.f.clock = v.f.clock.Add(fresh) })
		}, "stale"},
		"the clock steps back": {func(v *vzFixture) {
			v.during(func() { v.f.clock = v.f.clock.Add(-time.Second) })
		}, "stale"},

		// lsof's answer.
		"lsof exits 1":                  {func(v *vzFixture) { v.f.fail["lsof"] = errors.New("exit status 1") }, "exit status 1"},
		"lsof says nothing":             {func(v *vzFixture) { v.f.commands["lsof"] = "" }, report},
		"lsof lacks a final newline":    {func(v *vzFixture) { v.f.commands["lsof"] = strings.TrimSuffix(v.f.commands["lsof"], "\n") }, report},
		"lsof reports one process":      {func(v *vzFixture) { v.f.commands["lsof"] = v.open(101, "apple1") }, report},
		"lsof reports an extra file":    {func(v *vzFixture) { v.f.commands["lsof"] += "f6\n" }, report},
		"a mapping, not a descriptor":   {func(v *vzFixture) { v.lsofReplace("f5", "ftxt") }, line},
		"a descriptor with a lock mode": {func(v *vzFixture) { v.lsofReplace("f5", "f5u") }, line},
		"a device without 0x":           {func(v *vzFixture) { v.lsofReplace("D0x", "D") }, line},
		"an inode that is no number":    {func(v *vzFixture) { v.lsofReplace("\ni", "\ni?") }, line},
		"fields out of order":           {func(v *vzFixture) { v.lsofReplace("p101\nf5", "f5\np101") }, line},
		"another device": {func(v *vzFixture) {
			v.lsofReplace("D0x", "D0x1")
		}, "holds none of the disks"},

		// The match between processes and disks.
		"an unrelated VM in a guest's place": {func(v *vzFixture) {
			v.f.commands["lsof"] = v.open(101, "apple1") + v.open(202, lane2)
		}, "holds none of the disks"},
		"two processes hold one disk": {func(v *vzFixture) {
			v.f.commands["lsof"] = v.open(101, lane1) + v.open(202, lane1)
		}, "two processes hold the disk"},
		"one process holds both disks": {func(v *vzFixture) {
			v.f.commands["lsof"] = v.open(101, "apple1") + v.open(101, lane1)
		}, "twice or unasked"},

		// The instance paths.
		"no disk":                        {func(v *vzFixture) { v.must(os.Remove(v.disk(lane1))) }, "no such file"},
		"lstat fails":                    {func(v *vzFixture) { v.lstat = func(string) (fs.FileInfo, error) { return nil, fs.ErrPermission } }, "permission denied"},
		"the disk is a link":             {func(v *vzFixture) { v.linked(v.disk(lane1)) }, link},
		"the disk has a second link":     {func(v *vzFixture) { v.must(os.Link(v.disk(lane1), v.disk(lane1)+".copy")) }, link},
		"the instance directory is link": {func(v *vzFixture) { v.linked(v.guests[0].Dir) }, dirLink},
		"the Lima home is a link":        {func(v *vzFixture) { v.linked(v.home) }, dirLink},
		"a guest listed twice":           {func(v *vzFixture) { v.guests[1] = v.guests[0] }, "shares its disk"},
		"a QEMU guest":                   {func(v *vzFixture) { v.guests[0].VMType = "qemu" }, "not vz"},
		"another Lima home":              {func(v *vzFixture) { v.guests[0].Dir = filepath.Join(filepath.Dir(v.home), "other", lane1) }, outside},
		"another instance's directory":   {func(v *vzFixture) { v.guests[0].Dir = v.guests[1].Dir }, outside},
		"a name that leaves the home": {func(v *vzFixture) {
			v.guests[0] = VZGuest{Instance: "..", Dir: filepath.Dir(v.home), VMType: "vz"}
		}, outside},
		"no name":              {func(v *vzFixture) { v.guests[0] = VZGuest{Dir: v.home, VMType: "vz"} }, outside},
		"a relative Lima home": {func(v *vzFixture) { v.home = "lima" }, "clean absolute path"},
		"an unclean Lima home": {func(v *vzFixture) { v.home += "/" }, "clean absolute path"},

		// The Tart layout.
		"no Tart disk":                 {tart(func(v *vzFixture) { v.must(os.Remove(v.tartDisk())) }), "no such file"},
		"the Tart disk is a link":      {tart(func(v *vzFixture) { v.linked(v.tartDisk()) }), link},
		"the Tart disk has two links":  {tart(func(v *vzFixture) { v.must(os.Link(v.tartDisk(), v.tartDisk()+".copy")) }), link},
		"the clone directory is link":  {tart(func(v *vzFixture) { v.linked(filepath.Dir(v.tartDisk())) }), dirLink},
		"the Tart vms directory links": {tart(func(v *vzFixture) { v.linked(filepath.Join(v.tart, "vms")) }), dirLink},
		"the Tart home is a link":      {tart(func(v *vzFixture) { v.linked(v.tart) }), dirLink},
		"a Tart disk is replaced": {tart(func(v *vzFixture) {
			v.during(func() {
				v.must(os.Rename(v.tartDisk(), v.tartDisk()+".old"))
				v.must(os.WriteFile(v.tartDisk(), nil, 0o600))
			})
		}), changed},
		"no Tart home":             {tart(func(v *vzFixture) { v.tart = "" }), "clean absolute path"},
		"an unclean Tart home":     {tart(func(v *vzFixture) { v.tart += "/" }), "clean absolute path"},
		"a clone with a path":      {tart(func(v *vzFixture) { v.guests[2].Dir = filepath.Dir(v.tartDisk()) }), onlyOne},
		"a clone with a VM type":   {tart(func(v *vzFixture) { v.guests[2].VMType = "vz" }), onlyOne},
		"a clone without a name":   {tart(func(v *vzFixture) { v.guests[2].Instance = "" }), notName},
		"a clone name that leaves": {tart(func(v *vzFixture) { v.guests[2].Instance = ".." }), notName},
		"a clone name that nests":  {tart(func(v *vzFixture) { v.guests[2].Instance = "nested/" + clone }), notName},
		"a clone listed twice":     {tart(func(v *vzFixture) { v.guests = append(v.guests, v.guests[2]) }), "shares its disk"},
		"one name in both homes": {tart(func(v *vzFixture) {
			v.must(os.MkdirAll(filepath.Join(v.tart, "vms", lane1), 0o700))
			v.must(os.WriteFile(filepath.Join(v.tart, "vms", lane1, "disk.img"), nil, 0o600))
			v.guests[2].Instance = lane1
		}), "two guests are named"},
		"an unlisted Tart clone": {tart(func(v *vzFixture) { v.guests = v.guests[:2] }), count},
		"an unrelated VM in a clone's place": {tart(func(v *vzFixture) {
			v.lsofReplace(v.openPath(303, v.tartDisk()), v.open(303, lane2))
		}), "holds none of the disks"},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVZFixture(t)
			tc.change(v)
			found, err := v.identify()
			if found != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, %v; want an error about %q", found, err, tc.want)
			}
		})
	}
}
