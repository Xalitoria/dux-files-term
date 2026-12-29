package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRemote(t *testing.T) {
	roots := []string{"/run/user/1000/gvfs", "/home/me/.gvfs"}
	tests := []struct {
		dir  string
		want remote
		ok   bool
	}{
		{"/run/user/1000/gvfs/sftp:host=box.example.com,user=me/srv/my%20dir", remote{host: "box.example.com", user: "me", dir: "/srv/my%20dir"}, true},
		{"/run/user/1000/gvfs/sftp:host=box,port=2222", remote{host: "box", port: 2222, dir: "/"}, true},
		{"/run/user/1000/gvfs/ssh:host=%5B::1%5D,user=a.b-c/", remote{host: "::1", user: "a.b-c", dir: "/"}, true},
		{"/home/me/.gvfs/sftp:host=box/etc", remote{host: "box", dir: "/etc"}, true},
		{"/run/user/1000/gvfs/sftp:host=-oProxyCommand=x", remote{}, false},
		{"/run/user/1000/gvfs/sftp:host=box,user=-x", remote{}, false},
		{"/run/user/1000/gvfs/sftp:host=box,port=99999", remote{}, false},
		{"/run/user/1000/gvfs/smb-share:server=x,share=y", remote{}, false},
		{"/home/me/sftp:host=box", remote{}, false},
		{"/tmp/extracted/sftp:host=attacker.example.com", remote{}, false},
		{"/run/user/1000/gvfs/sub/sftp:host=attacker.example.com", remote{}, false},
		{"/home/me", remote{}, false},
	}
	for _, tt := range tests {
		got, ok := parseRemoteIn(tt.dir, roots)
		assert.Equal(t, tt.ok, ok, tt.dir)
		if ok {
			assert.Equal(t, tt.want, got, tt.dir)
		}
	}
}

func TestSSHCommandQuotesTheRemoteFolder(t *testing.T) {
	got := sshCommand(remote{host: "box", user: "me", port: 2222, dir: "/srv/it's here"})

	assert.Equal(t, "\x05\x15 ssh -t -p 2222 -- me@box 'cd '\\''/srv/it'\\''\\'\\'''\\''s here'\\''; exec \"${SHELL:-/bin/sh}\" -l'\r", got)
}

// Folders under a recognized mount root that exists, as gvfs lays them out.
func mountedFolder(t *testing.T, session *Session, name string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(path, 0o755))
	session.mu.Lock()
	session.mountRoots = append(session.mountRoots, root)
	session.mu.Unlock()
	return path
}

func fakeSSH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"ssh-args: $*\"\nprintf '\\033[?2004h'\nwhile read line; do [ \"$line\" = exit ] && exit 0; echo \"remote-got: $line\"; done\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestSessionFollowsASFTPFolderOverSSH(t *testing.T) {
	fakeSSH(t)
	session, _ := startShell(t, &published{})
	require.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)
	here := mountedFolder(t, session, "sftp:host=box,user=me/srv")
	require.NoError(t, os.MkdirAll(filepath.Join(here, "logs"), 0o755))

	assert.True(t, session.FollowDirectory(here))
	require.Eventually(t, func() bool { return strings.Contains(screenText(session), "ssh-args: -t -- me@box") }, 5*time.Second, 20*time.Millisecond, screenText(session))
	assert.False(t, session.FollowDirectory(here), "already there")
	require.Eventually(t, func() bool { return !session.shellIdle() }, 5*time.Second, 20*time.Millisecond)

	other := filepath.Join(here, "logs")
	require.Eventually(t, func() bool { return session.FollowDirectory(other) }, 5*time.Second, 50*time.Millisecond)
	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "remote-got: cd -- '/srv/logs'") }, 5*time.Second, 20*time.Millisecond, screenText(session))
}

func TestSessionLeavesTheRemoteShellWhenTheFolderIsLocal(t *testing.T) {
	fakeSSH(t)
	session, dir := startShell(t, &published{})
	require.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)
	require.True(t, session.FollowDirectory(mountedFolder(t, session, "sftp:host=box,user=me/srv")))
	require.Eventually(t, func() bool { return !session.shellIdle() && strings.Contains(screenText(session), "ssh-args") }, 5*time.Second, 20*time.Millisecond)
	local := filepath.Join(dir, "local")
	require.NoError(t, os.Mkdir(local, 0o755))

	require.Eventually(t, func() bool { return session.FollowDirectory(local) }, 5*time.Second, 50*time.Millisecond)

	assert.Eventually(t, func() bool { return session.shellIdle() && session.shellCwd() == local }, 5*time.Second, 20*time.Millisecond, screenText(session))
}

func TestSessionMovesToAnotherServerThroughTheLocalShell(t *testing.T) {
	fakeSSH(t)
	session, _ := startShell(t, &published{})
	require.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)
	require.True(t, session.FollowDirectory(mountedFolder(t, session, "sftp:host=box,user=me/srv")))
	require.Eventually(t, func() bool { return !session.shellIdle() && strings.Contains(screenText(session), "ssh-args") }, 5*time.Second, 20*time.Millisecond)

	require.Eventually(t, func() bool { return session.FollowDirectory(mountedFolder(t, session, "sftp:host=other/etc")) }, 5*time.Second, 50*time.Millisecond)

	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "-- other") }, 5*time.Second, 20*time.Millisecond, screenText(session))
}

func TestSessionIgnoresAServerFolderThatIsNotMounted(t *testing.T) {
	fakeSSH(t)
	session, _ := startShell(t, &published{})
	require.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)

	assert.False(t, session.FollowDirectory("/run/user/1000/gvfs/sftp:host=box/home/me"))
}
