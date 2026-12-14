package agent

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	systemUIDFloor = 1000  // UID_MIN in /etc/login.defs; below it is a system account
	nobodyUID      = 65534 // above the floor, but still a system account
)

// reservedSystemUsernames are names a panel account may never take, whether or
// not the matching package is installed yet. Lower-case.
var reservedSystemUsernames = map[string]bool{
	// Core Debian/Ubuntu base accounts.
	"root": true, "daemon": true, "bin": true, "sys": true, "sync": true,
	"games": true, "man": true, "lp": true, "mail": true, "news": true,
	"uucp": true, "proxy": true, "www-data": true, "backup": true,
	"list": true, "irc": true, "gnats": true, "nobody": true, "nogroup": true,
	// systemd + base services.
	"systemd-network": true, "systemd-resolve": true, "systemd-timesync": true,
	"systemd-coredump": true, "messagebus": true, "syslog": true, "sshd": true,
	"_apt": true, "tss": true, "uuidd": true, "tcpdump": true, "ntp": true,
	"landscape": true, "pollinate": true, "fwupd-refresh": true, "dnsmasq": true,
	// Datastores / mail / DNS / panel stack this product deploys & runs as.
	"mysql": true, "postgres": true, "postgresql": true, "redis": true,
	"mongodb": true, "mongod": true, "memcache": true, "memcached": true,
	"postfix": true, "dovecot": true, "dovenull": true, "opendkim": true,
	"opendmarc": true, "vmail": true, "clamav": true, "amavis": true,
	"spamd": true, "pdns": true, "powerdns": true, "pdns-admin": true,
	"nginx": true, "ftp": true, "pureftpd": true, "certbot": true,
	"serverpanel": true, "bzpanel": true,
}

// IsReservedSystemName reports whether name is on the static reserved list.
// The empty name counts as reserved.
func IsReservedSystemName(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return true
	}
	return reservedSystemUsernames[n]
}

// accountNameRegex bounds what may be handed to id / useradd / su / chown /
// systemd as an account name. Those tools also accept a bare numeric UID, so
// "0" would mean root while matching no /etc/passwd name: names with no passwd
// entry must therefore start with a letter or underscore (newNameRegex).
var (
	accountNameRegex = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.\-]*$`)
	newNameRegex     = regexp.MustCompile(`^[A-Za-z_]`)
)

// passwdPath is a variable only so tests can point it at a fixture.
var passwdPath = "/etc/passwd"

type passwdEntry struct {
	uid  int
	home string
}

// lookupPasswd returns name's passwd entry, or nil when it has none. A missing
// passwd file counts as "no entry" (Windows dev box); every other failure,
// including a malformed entry, is an error so callers fail closed.
func lookupPasswd(name string) (*passwdEntry, error) {
	f, err := os.Open(passwdPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// name:passwd:uid:gid:gecos:home:shell
		fields := strings.Split(sc.Text(), ":")
		if !strings.EqualFold(fields[0], name) {
			continue
		}
		if len(fields) < 7 {
			return nil, fmt.Errorf("malformed entry for %q in %s", name, passwdPath)
		}
		uid, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("malformed uid for %q in %s: %w", name, passwdPath, err)
		}
		return &passwdEntry{uid: uid, home: fields[5]}, nil
	}
	return nil, sc.Err()
}

// AssertHostingAccount is the gate in front of every operation that acts on,
// or runs something as, a Linux account (provisioning, chpasswd, usermod,
// userdel, pkill, crontab, su). It refuses system accounts and fails closed
// when /etc/passwd cannot be read.
//
// An existing account with uid >= 1000 passes even if its name is on the
// static list, provided its home is under /home: such an account predates the
// list and must stay manageable. The home check is what still refuses vmail,
// which this product creates with uid 5000.
func AssertHostingAccount(name string) error {
	if !accountNameRegex.MatchString(name) {
		return fmt.Errorf("invalid account name %q", name)
	}
	entry, err := lookupPasswd(name)
	if err != nil {
		return fmt.Errorf("cannot verify account %q: %w", name, err)
	}
	if entry == nil {
		if !newNameRegex.MatchString(name) {
			return fmt.Errorf("invalid account name %q", name)
		}
		if IsReservedSystemName(name) {
			return fmt.Errorf("%q is a reserved system account name", name)
		}
		return nil
	}
	if entry.uid < systemUIDFloor || entry.uid == nobodyUID ||
		(IsReservedSystemName(name) && !strings.HasPrefix(entry.home, "/home/")) {
		return fmt.Errorf("%q is a system account", name)
	}
	return nil
}

// AssertUsernameAssignable is the stricter gate for a NEW panel username: not
// reserved, and not the name of any account already on the server. The second
// rule also covers accounts above uid 1000 that are not ours to hand out, such
// as a cloud image's sudo-enabled "ubuntu" user.
func AssertUsernameAssignable(name string) error {
	if !accountNameRegex.MatchString(name) || !newNameRegex.MatchString(name) {
		return fmt.Errorf("invalid username %q", name)
	}
	if IsReservedSystemName(name) {
		return fmt.Errorf("username %q is reserved for a system account", name)
	}
	entry, err := lookupPasswd(name)
	if err != nil {
		return fmt.Errorf("cannot verify username %q: %w", name, err)
	}
	if entry != nil {
		return fmt.Errorf("username %q already belongs to an account on this server", name)
	}
	return nil
}
