package main

import (
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"

	pbkdf2passwords "github.com/varuniyer/PBKDF2-passwords"
)

// adminName is the administrative credential's name, and backupName is the name of the credential that
// a network backup logs in with. A project takes neither name.
const adminName, backupName = "admin", "backup"

// credentialKeyStart and a project's name are the stored key of the project's password hash, and
// projectKeyStart starts a project's prefix.
const credentialKeyStart, projectKeyStart = "c", "p"

// A credential is a name's password check, the hash text that the check came from, and the connections that
// logged in with it. The administrative and backup credentials have a nil prefix.
type credential struct {
	prefix      []byte
	check       *pbkdf2passwords.Check
	hash        string
	revoked     atomic.Bool
	connections map[net.Conn]bool
}

func newCredential(prefix []byte, check *pbkdf2passwords.Check, hash string) *credential {
	return &credential{prefix: prefix, check: check, hash: hash, connections: map[net.Conn]bool{}}
}

// credentials holds the administrative credential, the backup credential, which is nil while the server
// admits no network backup, and each project's. changing guards projects and every credential's connections.
type credentials struct {
	changing       sync.Mutex
	projects       map[string]*credential
	admin          *credential
	adminNetworks  []netip.Prefix
	backup         *credential
	backupNetworks []netip.Prefix
	unknown        *pbkdf2passwords.Check
}

// login checks a name's password and adds the connection to the credential's. An unknown name, and the
// administrative or backup name from outside its networks, costs the key derivation of a wrong password.
func (credentials *credentials) login(name, password string, socket net.Conn) (*credential, bool) {
	credentials.changing.Lock()
	found, known := credentials.projects[name]
	credentials.changing.Unlock()
	// A Unix socket's peer runs on this machine and has no IP address, so it logs in as both loopback addresses.
	peers := []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1}), netip.IPv6Loopback()}
	if socket.RemoteAddr().Network() != "unix" {
		peer, _ := netip.ParseAddrPort(socket.RemoteAddr().String())
		peers = []netip.Addr{peer.Addr().Unmap()}
	}
	admits := func(networks []netip.Prefix) bool {
		return slices.ContainsFunc(networks, func(network netip.Prefix) bool { return slices.ContainsFunc(peers, network.Contains) })
	}
	if name == adminName && admits(credentials.adminNetworks) {
		found, known = credentials.admin, true
	}
	if name == backupName && credentials.backup != nil {
		found, known = nil, false
		if admits(credentials.backupNetworks) {
			found, known = credentials.backup, true
		}
	}
	if !known {
		found = &credential{check: credentials.unknown}
	}
	if !found.check.AcceptsCached(password) || !known {
		return nil, false
	}
	credentials.changing.Lock()
	defer credentials.changing.Unlock()
	// A credential that was replaced or deleted during the check admits nobody.
	if found.revoked.Load() {
		return nil, false
	}
	found.connections[socket] = true
	return found, true
}

// replace puts a project's credential in place of its earlier one, which it revokes, and closes
// the earlier one's connections. A nil credential deletes the project's.
func (credentials *credentials) replace(name string, next *credential) {
	credentials.changing.Lock()
	defer credentials.changing.Unlock()
	if earlier, held := credentials.projects[name]; held {
		earlier.revoked.Store(true)
		for socket := range earlier.connections {
			socket.Close()
		}
	}
	if next == nil {
		delete(credentials.projects, name)
	} else {
		credentials.projects[name] = next
	}
}
