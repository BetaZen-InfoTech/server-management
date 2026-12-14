package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const samplePasswd = `root:x:0:0:root:/root:/bin/bash
www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin
svcacct:x:101:101::/nonexistent:/usr/sbin/nologin
nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin
vmail:x:5000:5000::/var/mail/vhosts:/usr/sbin/nologin
ubuntu:x:1000:1000:Ubuntu:/home/ubuntu:/bin/bash
vendor7:x:1200:1200::/home/vendor7:/bin/bash
redis:x:1300:1300::/home/redis:/bin/bash
9lives:x:1301:1301::/home/9lives:/bin/bash
badid:x:abc:1302::/home/badid:/bin/bash
short:x:1303
`

func usePasswd(t *testing.T, path string) {
	t.Helper()
	prev := passwdPath
	passwdPath = path
	t.Cleanup(func() { passwdPath = prev })
}

func usePasswdContents(t *testing.T, contents string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(p, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	usePasswd(t, p)
}

func check(t *testing.T, fn func(string) error, name string, wantOK bool) {
	t.Helper()
	if err := fn(name); (err == nil) != wantOK {
		t.Errorf("%q: err = %v, want ok = %v", name, err, wantOK)
	}
}

func TestAssertHostingAccount(t *testing.T) {
	usePasswdContents(t, samplePasswd)
	for name, ok := range map[string]bool{
		"vendor7":      true, // ordinary hosting account
		"redis":        true, // reserved name, but a real pre-existing hosting account
		"9lives":       true, // digit-first is fine when it really exists
		"newsite":      true, // not created yet
		"sp-shop-ab12": true, // synthetic project owner
		"root":         false,
		"ROOT":         false,
		"www-data":     false,
		"svcacct":      false, // uid < 1000, not on the static list
		"nobody":       false,
		"vmail":        false, // uid 5000, but no /home directory
		"mysql":        false, // reserved, not installed yet
		"0":            false, // numeric uid: `id 0` and User=0 are root
		"33":           false,
		"+0":           false,
		"#0":           false,
		"":             false,
		" root":        false,
		"root:x":       false,
		"a\nroot":      false,
		"-rf":          false,
		"../root":      false,
		"badid":        false, // unparseable entry fails closed
		"short":        false,
	} {
		check(t, AssertHostingAccount, name, ok)
	}
}

func TestAssertUsernameAssignable(t *testing.T) {
	usePasswdContents(t, samplePasswd)
	for name, ok := range map[string]bool{
		"newsite":    true,
		"jane.doe-1": true,
		"vendor7":    false, // already an account on the server
		"ubuntu":     false, // uid 1000 with sudo on cloud images
		"root":       false,
		"svcacct":    false,
		"mysql":      false,
		"0":          false,
		"9lives2":    false,
		"badid":      false,
		"":           false,
	} {
		check(t, AssertUsernameAssignable, name, ok)
	}
}

func TestAccountGatesWithoutPasswdFile(t *testing.T) {
	usePasswd(t, filepath.Join(t.TempDir(), "absent"))
	for _, fn := range []func(string) error{AssertHostingAccount, AssertUsernameAssignable} {
		check(t, fn, "newsite", true)
		check(t, fn, "www-data", false)
		check(t, fn, "0", false)
	}
}

func TestAccountGatesFailClosedOnReadError(t *testing.T) {
	usePasswd(t, t.TempDir()) // a directory: present, but not readable as a file
	for _, fn := range []func(string) error{AssertHostingAccount, AssertUsernameAssignable} {
		check(t, fn, "newsite", false)
	}
}

func TestAccountMutatorsRefuseSystemAccounts(t *testing.T) {
	usePasswdContents(t, samplePasswd)
	ctx := context.Background()
	for op, err := range map[string]error{
		"chpasswd": SetLinuxUserPassword(ctx, "root", "longenough"),
		"userdel":  DeleteLinuxUser(ctx, "root"),
		"rename":   RenameLinuxUserPreserve(ctx, "root", "root-del-1"),
		"jail":     JailUser(ctx, "root"),
		"unjail":   UnjailUser(ctx, "root"),
	} {
		// Match the message so a missing binary on this host can't pass for a refusal.
		if err == nil || !strings.Contains(err.Error(), "system account") {
			t.Errorf("%s on root: err = %v, want a system account refusal", op, err)
		}
	}
	if err := CreateLinuxUser(ctx, "root", "longenough"); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("useradd root: err = %v, want a reserved name refusal", err)
	}
}
