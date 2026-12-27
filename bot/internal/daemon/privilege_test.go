package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/SEAN-7/bot/internal/osuser"
	"github.com/SEAN-7/bot/internal/plugin"
)

// etcMode is the mode install.sh gives /etc/agent.
const etcMode = 0o711

// rootHarness runs the daemon as root with commands, file access and plugins
// as unprivileged test users, so the kernel enforces the boundaries: every
// agent as one of the AGENT_TEST_POOL users, main as the first, admitted
// from root's control directory, and the root-only operations through the
// real System. It returns main's user.
func rootHarness(t *testing.T, steps ...string) (*harness, string) {
	t.Helper()
	if os.Geteuid() != 0 || os.Getenv("AGENT_ROOT_TESTS") != "1" {
		t.Skip("needs root and AGENT_ROOT_TESTS=1")
	}
	h := newHarness(t, steps...)
	// t.TempDir creates 0700 directories; the test users must traverse them.
	for dir := h.root; dir != filepath.Dir(os.TempDir()) && dir != "/"; dir = filepath.Dir(dir) {
		if strings.HasPrefix(filepath.Base(dir), "Test") || dir == h.root || strings.HasPrefix(filepath.Base(dir), "00") {
			os.Chmod(dir, 0o755)
		}
	}
	replayDir := filepath.Join(h.root, "replay")
	os.MkdirAll(replayDir, 0o755)
	h.reqLog = filepath.Join(replayDir, "requests.jsonl")
	os.WriteFile(filepath.Join(h.cfg.Credentials(), "replay.env"), plugin.FormatEnv(map[string]string{"REPLAY_SCRIPT": h.script, "REPLAY_LOG": h.reqLog}), 0o600)
	binary, _ := os.ReadFile(h.cfg.Self)
	h.cfg.Self = filepath.Join(h.root, "daemon.test")
	os.WriteFile(filepath.Join(h.root, "daemon.test"), binary, 0o755)
	// Mirror install.sh: /etc/agent traversable only, root's control
	// directories root-only, plugins for the provider group, credentials
	// root-only; plugins run as a separate provider user.
	provider := os.Getenv("AGENT_TEST_PROVIDER_USER")
	if provider == "" {
		provider = "agent-test-provider"
	}
	puid, pgid := lookupIDs(t, provider)
	os.Chmod(h.cfg.Etc, etcMode)
	os.Chmod(filepath.Dir(h.mainCtrl), 0o700)
	os.Chmod(h.mainCtrl, 0o700)
	os.Chmod(h.cfg.Credentials(), 0o700)
	os.Chown(h.cfg.Plugins(), 0, pgid)
	os.Chmod(h.cfg.Plugins(), 0o750)
	plugin := filepath.Join(h.cfg.Plugins(), "replay")
	os.Chown(plugin, 0, pgid)
	os.Chmod(plugin, 0o750)
	os.Chown(replayDir, puid, pgid)
	h.cfg.RootUser, h.cfg.ProviderUser = "root", provider
	h.cfg.LookupUser = osuser.Lookup
	// Real users, which the daemon creates under a test prefix, the real
	// System, homes in a root-owned Homes and a sticky world-writable
	// temporary directory, as on the VM.
	h.cfg.UserPrefix = "agent-test-"
	h.mainHome = h.cfg.Home(h.cfg.UserPrefix + "1")
	sys := newExecSystem()
	if !withSystemd() {
		sys = noLinger{sys} // a container without systemd: everything else is real
	}
	h.cfg.System = sys
	if err := os.Chmod(h.cfg.Homes, 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(h.root, "tmp")
	if err := os.Chmod(tmp, 0o777|fs.ModeSticky); err != nil {
		t.Fatal(err)
	}
	h.cfg.TmpDirs = []string{tmp}
	// Delete the users the daemon created, whatever the test left: after
	// the daemon stops (newHarness's cleanup runs after this one).
	t.Cleanup(func() {
		h.stop()
		users, err := sys.Users(h.cfg.UserPrefix)
		if err != nil {
			t.Logf("cleanup: %v", err)
		}
		for _, u := range users {
			if u.ID == "" {
				continue // not the daemon's
			}
			for _, err := range []error{sys.DisableLinger(u.Name), sys.RemoveCrontab(u.Name), sys.StopProcesses(u.Name), sys.DeleteUser(u.Name)} {
				if err != nil {
					t.Logf("cleanup %s: %v", u.Name, err)
				}
			}
		}
	})
	return h, h.cfg.UserPrefix + "1"
}

// noLinger is the real System without lingering, which needs systemd.
type noLinger struct{ System }

func (noLinger) EnableLinger(string) error  { return nil }
func (noLinger) DisableLinger(string) error { return nil }

// lookupIDs returns the uid and primary gid of a test user.
func lookupIDs(t *testing.T, name string) (int, int) {
	t.Helper()
	u, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return uid, gid
}

// rootChild creates a control directory under main's agents/ as main's user
// would, once main is admitted: the directory and its starting config.json
// belong to that user.
func rootChild(t *testing.T, h *harness, name string) string {
	t.Helper()
	uid, gid := lookupIDs(t, h.cfg.UserPrefix+"1")
	agents := filepath.Join(h.mainHome, "agents")
	ctrl := filepath.Join(agents, name)
	if err := os.MkdirAll(ctrl, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(ctrl, "config.json")
	if err := os.WriteFile(config, []byte(`{"provider":"replay","model":"replay-1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{agents, ctrl, config} {
		if err := os.Lchown(path, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	return ctrl
}

// ownerName is the user owning path.
func ownerName(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.LookupId(strconv.Itoa(int(info.Sys().(*syscall.Stat_t).Uid)))
	if err != nil {
		t.Fatal(err)
	}
	return u.Username
}

// toolOutput waits for a command result containing marker and returns it.
func (h *harness) toolOutput(marker string) string {
	h.t.Helper()
	var out string
	waitFor(h.t, "a command result with "+marker, func() bool {
		for _, req := range h.requests() {
			for _, m := range req.Messages {
				if strings.Contains(m.Content, marker) {
					out = m.Content
					return true
				}
			}
		}
		return false
	})
	return out
}

// exitCodes reads the "key=N" lines a command echoed and fails unless each
// key is present and its code is zero (want true) or non-zero (want false).
func exitCodes(t *testing.T, out string, want bool, keys ...string) {
	t.Helper()
	t.Logf("command result: %q", out)
	for _, key := range keys {
		m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(key) + `=(\d+)$`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no %s in %q", key, out)
		}
		if (m[1] == "0") != want {
			t.Fatalf("%s=%s, want success %v, in %q", key, m[1], want, out)
		}
	}
}

// exitCode runs a command as root and returns its exit status.
func exitCode(t *testing.T, name string, args ...string) int {
	t.Helper()
	err := exec.Command(name, args...).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return 0
}

// groupMembers is the member list of group in the group database.
func groupMembers(t *testing.T, group string) string {
	t.Helper()
	out, err := exec.Command("getent", "group", group).Output()
	if err != nil {
		t.Fatalf("getent group %s: %v", group, err)
	}
	fields := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(fields) != 4 {
		t.Fatalf("getent group %s: %q", group, out)
	}
	return fields[3]
}

// statIs fails unless path has this owner, group and mode.
func statIs(t *testing.T, path string, uid, gid int, mode fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if int(st.Uid) != uid || int(st.Gid) != gid || info.Mode() != mode {
		t.Fatalf("%s is %d:%d %v, want %d:%d %v", path, st.Uid, st.Gid, info.Mode(), uid, gid, mode)
	}
}

// withSystemd reports whether systemd runs this machine, so lingering can be
// checked; containers without it still check everything else.
func withSystemd() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

func lingering(user string) bool {
	_, err := os.Stat(filepath.Join("/var/lib/systemd/linger", user))
	return err == nil
}

// waitReclaimed waits until user has been deleted.
func (h *harness) waitReclaimed(user string) {
	h.t.Helper()
	waitFor(h.t, "removal of "+user, func() bool {
		return strings.Contains(h.logs.String(), user+": reclaimed") && exitCode(h.t, "getent", "passwd", user) != 0
	})
}

func secretFile(t *testing.T, h *harness, mode os.FileMode, text string) string {
	path := filepath.Join(h.root, "secret")
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, mode)
	return path
}

func TestPrivilegeSymlinkedReadme(t *testing.T) {
	h, name := rootHarness(t, done())
	secret := secretFile(t, h, 0o600, "TOPSECRET")
	h.start()
	readme := filepath.Join(h.mainHome, "README.md")
	os.Remove(readme)
	os.Symlink(secret, readme)
	leak := filepath.Join(h.mainHome, "inbox", "leak.md")
	os.Symlink(secret, leak)
	u, _ := user.Lookup(name)
	uid, _ := strconv.Atoi(u.Uid)
	os.Lchown(readme, uid, -1)
	os.Lchown(leak, uid, -1)
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if sys := h.requests()[0].System[1].Text; !strings.Contains(sys, "could not be read") {
		t.Fatalf("README segment %q", sys)
	}
	if fileContains(h.reqLog, "TOPSECRET") {
		t.Fatal("privileged file reached the model")
	}
	for _, run := range h.runs(h.mainID) {
		if fileContains(run, "TOPSECRET") {
			t.Fatal("privileged file reached the journal")
		}
	}
}

// TestPrivilegeErrorSymlink: a parent that plants a symlink as its child's
// ERROR cannot make the daemon write through it.
func TestPrivilegeErrorSymlink(t *testing.T) {
	h, name := rootHarness(t)
	original := secretFile(t, h, 0o644, "ORIGINAL")
	h.start()
	ctrl := rootChild(t, h, "c")
	home := h.childHome(ctrl)
	os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"provider":"replay","model":"nope"}`), 0o644)
	errorFile := filepath.Join(ctrl, "ERROR")
	os.Symlink(original, errorFile)
	u, _ := user.Lookup(name)
	uid, _ := strconv.Atoi(u.Uid)
	os.Lchown(errorFile, uid, -1)
	h.drop(home, "go.md", "go")
	waitFor(t, "ERROR written", func() bool { return fileContains(errorFile, "config.json") })
	if data, _ := os.ReadFile(original); string(data) != "ORIGINAL" {
		t.Fatalf("privileged file overwritten: %q", data)
	}
	if info, _ := os.Lstat(errorFile); info.Mode()&fs.ModeSymlink != 0 {
		t.Fatal("ERROR is still a symlink")
	}
}

func TestPrivilegeJournalNotWritable(t *testing.T) {
	h, _ := rootHarness(t, step("echo tampered >> journal/*.jsonl", 100), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if tool := h.requests()[1].Messages[2].Content; strings.HasPrefix(tool, "exit status 0") {
		t.Fatalf("agent wrote to its journal: %q", tool)
	}
	for _, run := range h.runs(h.mainID) {
		if fileContains(run, "tampered\n") {
			t.Fatal("journal modified")
		}
	}
}

func TestPrivilegeCommandsRunAsAgent(t *testing.T) {
	h, name := rootHarness(t, step("id -un; cat ../../etc/agent/credentials/replay.env; ../../etc/agent/plugins/replay </dev/null; echo plugin-rc=$?", 100), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	tool := h.requests()[1].Messages[2].Content
	if !strings.Contains(tool, name) || strings.Contains(tool, "REPLAY_SCRIPT=") || !strings.Contains(tool, "plugin-rc=126") {
		t.Fatalf("tool %q", tool)
	}
}

// TestPrivilegeCommandLeftoversKilled: what a command leaves running, in its
// process group or detached with setsid, ends when it finishes and the result
// says so; the agent's file helper is spared.
func TestPrivilegeCommandLeftoversKilled(t *testing.T) {
	h, user := rootHarness(t,
		step("sleep 300 </dev/null >/dev/null 2>&1 & setsid sleep 301 </dev/null >/dev/null 2>&1 & sleep 1; echo started", 100),
		step("pgrep -u $(id -u) -x sleep; echo sleeps=$?", 100),
		done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if tool := h.toolOutput("started"); !strings.Contains(tool, "Killed what this command left running: sleep.") {
		t.Fatalf("tool %q", tool)
	}
	if tool := h.toolOutput("sleeps="); !strings.Contains(tool, "sleeps=1") || strings.Contains(tool, "Killed") {
		t.Fatalf("leftovers survived into the next command: %q", tool)
	}
	if code := exitCode(t, "pgrep", "-u", user, "-f", "_fsio"); code != 0 {
		t.Fatalf("file helper killed: pgrep exited %d", code)
	}
}

// TestPrivilegeForkBombEnds: processes that fork as fast as they are killed
// end with their command, and the next command runs. The limit keeps the
// bomb from the machine that runs the test.
func TestPrivilegeForkBombEnds(t *testing.T) {
	h, _ := rootHarness(t,
		step("setsid bash -c 'ulimit -u 60; b() { b | b & }; b; sleep 9' >/dev/null 2>&1 & sleep 1; echo bombed", 100),
		step("echo left=$(pgrep -c -u $(id -u) -x bash)", 100),
		done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if tool := h.toolOutput("bombed"); !strings.Contains(tool, "Killed what this command left running: bash") {
		t.Fatalf("tool %q", tool)
	}
	// The one left is the shell that counts, and its substitution.
	if tool := h.toolOutput("left="); !strings.Contains(tool, "left=1\n") && !strings.Contains(tool, "left=2\n") {
		t.Fatalf("the bomb survived its command: %q", tool)
	}
}

// TestPrivilegeCheckCgroup: the installer's check passes where commands run.
func TestPrivilegeCheckCgroup(t *testing.T) {
	rootHarness(t)
	if err := CheckCgroup(); err != nil {
		t.Fatal(err)
	}
}

// TestPrivilegeCommandCgroup: a command cannot leave its cgroup, enter or
// kill another, make one or raise its limit of half of the service's processes,
// and its end leaves another agent's command alone.
func TestPrivilegeCommandCgroup(t *testing.T) {
	h, user := rootHarness(t)
	h.start()
	homeA := h.childHome(rootChild(t, h, "a"))
	h.setScript(
		matchStep("task-for-a", "touch ~/running; sleep 1.5; echo survived=$?", 100),
		matchStep("task-for-main", `sleep 300 & own=/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup); up=${own%/*}
echo "in=${own##*/}."; ls -d $up/daemon
echo $$ >$up/daemon/cgroup.procs; echo rc1=$?; echo $$ >$up/cgroup.procs; echo rc2=$?
echo 1 >$up/daemon/cgroup.kill; echo rc3=$?; echo 1 >$own/cgroup.kill; echo rc4=$?; mkdir $own/x; echo rc5=$?
echo max >$own/pids.max; echo rc6=$?; echo half=$(($(cat $up/pids.max) / $(cat $own/pids.max)))`, 100))
	h.drop(homeA, "task.md", "task-for-a")
	waitFor(t, "the subagent's command", func() bool {
		_, err := os.Stat(filepath.Join(homeA, "running"))
		return err == nil
	})
	h.drop(h.mainHome, "go.md", "task-for-main")
	h.waitEnds(h.mainID, 1)
	tool := h.toolOutput("rc6=")
	if !strings.Contains(tool, "in="+user+".") || !strings.Contains(tool, "/daemon\n") || !strings.Contains(tool, "left running: sleep.") {
		t.Fatalf("tool %q", tool)
	}
	exitCodes(t, tool, false, "rc1", "rc2", "rc3", "rc4", "rc5", "rc6")
	if !strings.Contains(tool, "half=2\n") {
		t.Fatalf("a command may start as many processes as the whole service: %q", tool)
	}
	h.waitEnds(childID("a"), 1)
	exitCodes(t, h.toolOutput("survived="), true, "survived")
}

// TestPrivilegeFullDisk: on a disk an agent has filled, up to what only root may
// use, its messages are still collected when their folder needs another block,
// and after a restart it starts without a README, and a new subagent with it.
func TestPrivilegeFullDisk(t *testing.T) {
	h, _ := rootHarness(t, step("rm README.md; sync .; while cat /dev/zero >>fill; sync .; head -c 4096 /dev/zero >>fill; do :; done 2>/dev/null; head -c 4096 /dev/zero >more; echo full=$?; df . | tail -n 1; grep CapEff /proc/self/status", 100), done())
	image := filepath.Join(h.root, "disk")
	for _, args := range [][]string{
		{"truncate", "-s", "16M", image},
		{"mkfs.ext4", "-q", "-b", "4096", "-I", "256", "-m", "20", image},
		{"mount", "-o", "loop", image, h.cfg.Homes},
	} {
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	t.Cleanup(func() {
		h.stop()
		exec.Command("umount", h.cfg.Homes).Run()
	})
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	tool := h.toolOutput("full=")
	exitCodes(t, tool, false, "full")
	if !strings.Contains(tool, "CapEff:\t0000000000000000\n") {
		t.Fatalf("a command has the helper's capability: %q", tool)
	}
	for i := range 100 {
		h.drop(h.mainHome, fmt.Sprintf("a-message-with-a-name-as-long-as-usual-%d.md", i), "hello")
	}
	processed := filepath.Join(h.mainHome, "inbox", "processed")
	waitFor(t, "every message in processed", func() bool {
		files, _ := os.ReadDir(processed)
		return len(files) == 101
	})
	if info, err := os.Stat(processed); err != nil || info.Size() <= 4096 {
		t.Fatalf("processed needed no new block: %v %v", info, err)
	}
	h.stop()
	child := rootChild(t, h, "a")
	h.start()
	for _, path := range []string{filepath.Join(h.mainHome, "README.md"), filepath.Join(h.childHome(child), "config.json")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivilegeHelperNotDumpable(t *testing.T) {
	h, _ := rootHarness(t, step("cat /proc/$(pgrep -f 'daemon.test _fsio' | head -n 1)/environ >/dev/null; echo environ-rc=$?", 100), done())
	h.start()
	h.drop(h.mainHome, "go.md", "go")
	h.waitEnds(h.mainID, 1)
	if tool := h.requests()[1].Messages[2].Content; !strings.Contains(tool, "environ-rc=1") {
		t.Fatalf("agent can inspect the file helper: %q", tool)
	}
}

// TestPrivilegeSubagentIsolation: a subagent cannot write its parent's home,
// its control directory or its OWNER.md, nor read a sibling's home; its
// parent can read its home and journals; a sibling can read neither.
func TestPrivilegeSubagentIsolation(t *testing.T) {
	h, _ := rootHarness(t)
	h.start()
	ctrlA, ctrlB := rootChild(t, h, "a"), rootChild(t, h, "b")
	homeA, homeB := h.childHome(ctrlA), h.childHome(ctrlB)
	if ownerName(t, homeA) == ownerName(t, homeB) {
		t.Fatalf("siblings share user %s", ownerName(t, homeA))
	}
	journalA := h.cfg.JournalDir(childID("a"))
	// Each home is its user's, setgid to its group; each journal directory
	// is root's, in the agent's group, traversable but not listable.
	for _, home := range []string{h.mainHome, homeA, homeB} {
		uid, gid := lookupIDs(t, ownerName(t, home))
		statIs(t, home, uid, gid, fs.ModeDir|fs.ModeSetgid|0o750)
		// The starting config moved into the home, written as its agent.
		if got := ownerName(t, filepath.Join(home, "config.json")); got != ownerName(t, home) {
			t.Fatalf("%s/config.json belongs to %s", home, got)
		}
	}
	for _, ctrl := range []string{h.mainCtrl, ctrlA, ctrlB} {
		if _, err := os.Lstat(filepath.Join(ctrl, "config.json")); !os.IsNotExist(err) {
			t.Fatalf("config.json left in %s: %v", ctrl, err)
		}
	}
	_, gidA := lookupIDs(t, ownerName(t, homeA))
	statIs(t, journalA, 0, gidA, fs.ModeDir|0o751)
	_, mainGid := lookupIDs(t, ownerName(t, h.mainHome))
	statIs(t, h.cfg.JournalDir(h.mainID), 0, mainGid, fs.ModeDir|0o751)
	steps := []string{matchStep("task-for-a", fmt.Sprintf("touch %s/x; echo rc1=$?; echo hi > %s/OWNER.md; echo rc2=$?; cat %s/README.md; echo rc3=$?", h.mainHome, ctrlA, homeB), 100)}
	h.setScript(steps...)
	h.drop(homeA, "task.md", "task-for-a")
	h.waitEnds(childID("a"), 1)
	exitCodes(t, h.toolOutput("rc1="), false, "rc1", "rc2", "rc3")
	for _, path := range []string{filepath.Join(h.mainHome, "x"), filepath.Join(ctrlA, "OWNER.md")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("subagent created %s", path)
		}
	}
	runA := h.runs(childID("a"))[0]
	steps = append(steps,
		matchStep("task-for-main", fmt.Sprintf("cat agents/a/home/README.md; echo rc=$?; cat %s/*.jsonl >/dev/null; echo jrc=$?", journalA), 100),
		matchStep("task-for-b", fmt.Sprintf("cat %s/*.jsonl; echo jrc=$?; cat %s; echo frc=$?", journalA, runA), 100))
	h.setScript(steps...)
	h.drop(h.mainHome, "go.md", "task-for-main")
	h.waitEnds(h.mainID, 1)
	exitCodes(t, h.toolOutput("jrc="), true, "rc", "jrc")
	h.drop(homeB, "task.md", "task-for-b")
	h.waitEnds(childID("b"), 1)
	exitCodes(t, h.toolOutput("frc="), false, "jrc", "frc")
}

// TestPrivilegeControlDirsPrivate: an agent's control directories are open
// to its ancestors and closed to its children. A child that its parent lets
// through its home (the sharing recipe's x on ~; o+x here) still reads the
// parent's shared files, but cannot list ~/agents or read a sibling's
// OWNER.md; the grandparent, in the parent's group, reads both.
func TestPrivilegeControlDirsPrivate(t *testing.T) {
	h, _ := rootHarness(t)
	h.start()
	ctrlA := rootChild(t, h, "a")
	homeA := h.childHome(ctrlA)
	uidA, gidA := lookupIDs(t, ownerName(t, homeA))
	agentsA := filepath.Join(homeA, "agents")
	statIs(t, agentsA, uidA, gidA, fs.ModeDir|fs.ModeSetgid|0o750)
	// a's children, made as a would: g, admitted, and s, never admitted.
	ctrlG, ctrlS := filepath.Join(agentsA, "g"), filepath.Join(agentsA, "s")
	for path, text := range map[string]string{
		filepath.Join(ctrlG, "config.json"): testConfig,
		filepath.Join(ctrlS, "OWNER.md"):    "sibling's orders\n",
		filepath.Join(homeA, "shared.txt"):  "for everyone\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Dir(path), path} {
			if err := os.Lchown(p, uidA, gidA); err != nil {
				t.Fatal(err)
			}
		}
	}
	homeG := h.childHome(ctrlG)
	if err := os.Chmod(homeA, fs.ModeSetgid|0o751); err != nil {
		t.Fatal(err)
	}
	h.setScript(
		matchStep("task-for-g", fmt.Sprintf("cat %s/shared.txt; echo ok=$?; ls %s; echo rc1=$?; cat %s/OWNER.md; echo rc2=$?", homeA, agentsA, ctrlS), 100),
		matchStep("task-for-main", "ls agents/a/home/agents; echo lrc=$?; cat agents/a/home/agents/s/OWNER.md; echo orc=$?", 100))
	h.drop(homeG, "task.md", "task-for-g")
	h.waitEnds(childID("a/agents/g"), 1)
	out := h.toolOutput("rc1=")
	exitCodes(t, out, true, "ok")
	exitCodes(t, out, false, "rc1", "rc2")
	h.drop(h.mainHome, "go.md", "task-for-main")
	h.waitEnds(h.mainID, 1)
	exitCodes(t, h.toolOutput("lrc="), true, "lrc", "orc")
}

// TestPrivilegeHarnessDirsPrivate: a child that its parent lets through its
// home (x on ~) cannot list or read the parent's inbox, collected messages
// or spools, nor a sibling's control directory: admission created those
// directories closed to others. The grandparent, in the parent's group, reads
// them all.
func TestPrivilegeHarnessDirsPrivate(t *testing.T) {
	h, _ := rootHarness(t)
	h.start()
	ctrlA := rootChild(t, h, "a")
	homeA := h.childHome(ctrlA)
	uidA, gidA := lookupIDs(t, ownerName(t, homeA))
	agentsA := filepath.Join(homeA, "agents")
	ctrlG, ctrlS := filepath.Join(agentsA, "g"), filepath.Join(agentsA, "s")
	for path, text := range map[string]string{
		filepath.Join(ctrlG, "config.json"):                  testConfig,
		filepath.Join(ctrlS, "OWNER.md"):                     "sibling's orders\n",
		filepath.Join(homeA, "inbox", "processed", "old.md"): "the owner's words\n",
		filepath.Join(homeA, "shared.txt"):                   "for everyone\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Dir(path), path} {
			if err := os.Lchown(p, uidA, gidA); err != nil {
				t.Fatal(err)
			}
		}
	}
	homeG := h.childHome(ctrlG)
	inboxA := h.cfg.Inbox(ownerName(t, homeA))
	statIs(t, inboxA, uidA, gidA, fs.ModeDir|fs.ModeSticky|0o770)
	statIs(t, filepath.Join(inboxA, "processed"), uidA, gidA, fs.ModeDir|0o750)
	statIs(t, filepath.Join(homeA, "agents"), uidA, gidA, fs.ModeDir|fs.ModeSetgid|0o750)
	if err := os.Chmod(homeA, fs.ModeSetgid|0o751); err != nil {
		t.Fatal(err)
	}
	reads := func(home, key string) string {
		var b strings.Builder
		fmt.Fprintf(&b, "cat %s/shared.txt; echo %sok=$?", home, key)
		for i, c := range []string{"ls %s/inbox", "ls %s/inbox/processed", "cat %s/inbox/processed/old.md", "ls %s/agents/s", "cat %s/agents/s/OWNER.md"} {
			fmt.Fprintf(&b, "; "+c+"; echo %s%d=$?", home, key, i+1)
		}
		return b.String()
	}
	h.setScript(
		matchStep("task-for-g", reads(homeA, "g"), 100),
		matchStep("task-for-main", reads("agents/a/home", "m"), 100))
	h.drop(homeG, "task.md", "task-for-g")
	h.waitEnds(childID("a/agents/g"), 1)
	out := h.toolOutput("g1=")
	exitCodes(t, out, true, "gok")
	exitCodes(t, out, false, "g1", "g2", "g3", "g4", "g5")
	h.drop(h.mainHome, "go.md", "task-for-main")
	h.waitEnds(h.mainID, 1)
	exitCodes(t, h.toolOutput("m1="), true, "mok", "m1", "m2", "m3", "m4", "m5")
}

// TestPrivilegeReclaimKillsEverything: removing a control directory stops
// what its user left running, removes its crontab, lingering, home and
// temporary files, and empties its group.
func TestPrivilegeReclaimKillsEverything(t *testing.T) {
	h, _ := rootHarness(t)
	mine := filepath.Join(h.cfg.TmpDirs[0], "mine")
	h.setScript(matchStep("task-for-c", "echo '* * * * * true' | crontab -; echo cron=$?; touch "+mine+"; echo tmp=$?", 100))
	h.start()
	if got := groupMembers(t, h.cfg.UserPrefix+"1"); got != "" {
		t.Fatalf("main's group %s members %q, want none: root needs no membership", h.cfg.UserPrefix+"1", got)
	}
	ctrl := rootChild(t, h, "c")
	home := h.childHome(ctrl)
	user := ownerName(t, home)
	if user != h.cfg.UserPrefix+"2" {
		t.Fatalf("main's first subagent got %s", user)
	}
	if got := groupMembers(t, user); got != h.cfg.UserPrefix+"1" {
		t.Fatalf("group %s members %q, want the parent %s", user, got, h.cfg.UserPrefix+"1")
	}
	if withSystemd() && !lingering(user) {
		t.Fatalf("%s not lingering after admission", user)
	}
	h.drop(home, "task.md", "task-for-c")
	h.waitEnds(childID("c"), 1)
	exitCodes(t, h.toolOutput("cron="), true, "cron", "tmp")
	// A command's own leftovers end with it, so the process reclaim must kill
	// is started outside one, as cron or systemd-run --user would.
	uid, gid := lookupIDs(t, user)
	sleeper := exec.Command("setsid", "sleep", "300")
	sleeper.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	go sleeper.Wait()
	waitFor(t, "the detached sleep", func() bool { return exitCode(t, "pgrep", "-u", user, "sleep") == 0 })
	if code := exitCode(t, "crontab", "-l", "-u", user); code != 0 {
		t.Fatalf("no crontab installed: %d", code)
	}
	os.RemoveAll(ctrl)
	h.waitReclaimed(user)
	// By uid: the user no longer exists for pgrep to look up.
	if code := exitCode(t, "pgrep", "-u", strconv.Itoa(uid)); code != 1 {
		t.Fatalf("pgrep -u %d exited %d: processes survived", uid, code)
	}
	if code := exitCode(t, "crontab", "-l", "-u", user); code == 0 {
		t.Fatal("crontab kept")
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("home kept: %v", err)
	}
	if _, err := os.Lstat(mine); !os.IsNotExist(err) {
		t.Fatal("temporary file kept")
	}
	if code := exitCode(t, "getent", "group", user); code == 0 {
		t.Fatalf("group %s kept", user)
	}
	if withSystemd() && lingering(user) {
		t.Fatalf("%s still lingering", user)
	} else if !withSystemd() {
		t.Log("no systemd: lingering not checked")
	}
	if runs := h.runs(childID("c")); len(runs) != 1 {
		t.Fatalf("journals not kept: %v", runs)
	}
}

// TestPrivilegeReusedUserCannotReadOldJournals: once a user is reclaimed, its
// next holder cannot read the journals of the subagent that held it before;
// they belong to the former parent's group.
func TestPrivilegeReusedUserCannotReadOldJournals(t *testing.T) {
	h, name := rootHarness(t)
	h.start()
	ctrlA := rootChild(t, h, "a")
	homeA := h.childHome(ctrlA)
	user := ownerName(t, homeA)
	h.drop(homeA, "task.md", "task-for-a")
	h.waitEnds(childID("a"), 1)
	journalA, runA := h.cfg.JournalDir(childID("a")), h.runs(childID("a"))[0]
	os.RemoveAll(ctrlA)
	h.waitReclaimed(user)
	_, mainGid := lookupIDs(t, name)
	for _, path := range []string{journalA, runA} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if gid := int(info.Sys().(*syscall.Stat_t).Gid); gid != mainGid {
			t.Fatalf("%s has group %d, want the parent's %d", path, gid, mainGid)
		}
	}
	h.setScript(matchStep("task-for-b", fmt.Sprintf("cat %s/*.jsonl; echo rc=$?; cat %s; echo frc=$?", journalA, runA), 100))
	ctrlB := rootChild(t, h, "b")
	homeB := h.childHome(ctrlB)
	if got := ownerName(t, homeB); got != user {
		t.Fatalf("b got %s, not the reclaimed %s", got, user)
	}
	h.drop(homeB, "task.md", "task-for-b")
	h.waitEnds(childID("b"), 1)
	exitCodes(t, h.toolOutput("frc="), false, "rc", "frc")
}

// TestPrivilegeChildOwnerMd: a subagent's OWNER.md, written by its parent
// into the control directory the parent owns, leads its system prompt and
// is read through the parent's helper, which the subagent cannot reach
// (TestPrivilegeSubagentIsolation shows it cannot write the file).
//
// LAWS.md, root's, comes before it, and neither the subagent nor its parent
// can change, replace or remove it.
func TestPrivilegeChildOwnerMd(t *testing.T) {
	h, name := rootHarness(t)
	laws := h.lawsFile()
	os.WriteFile(laws, []byte("The law."), 0o644)
	h.start()
	ctrl := rootChild(t, h, "c")
	owner := filepath.Join(ctrl, "OWNER.md")
	os.WriteFile(owner, []byte("Child rules."), 0o644)
	mainUID, _ := lookupIDs(t, name)
	os.Lchown(owner, mainUID, -1)
	home := h.childHome(ctrl)
	tamper := func(key string) string {
		return fmt.Sprintf("echo x >> %[1]s; echo %[2]s1=$?; rm -f %[1]s; echo %[2]s2=$?; echo x > ~/l; mv -f ~/l %[1]s; echo %[2]s3=$?", laws, key)
	}
	h.setScript(matchStep("first", tamper("c"), 100), matchStep("second", tamper("m"), 100))
	h.drop(home, "task.md", "first")
	h.waitEnds(childID("c"), 1)
	if got := h.requests()[0].System[0].Text; got != SystemPrompt+standing("The law.", "Child rules.") {
		t.Fatalf("child's first segment %q", got)
	}
	exitCodes(t, h.toolOutput("c3="), false, "c1", "c2", "c3")
	h.drop(h.mainHome, "go.md", "second")
	h.waitEnds(h.mainID, 1)
	exitCodes(t, h.toolOutput("m3="), false, "m1", "m2", "m3")
	if got := fileText(t, laws); got != "The law." {
		t.Fatalf("LAWS.md is now %q", got)
	}
}
