package ldap

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"

	"golang.org/x/crypto/md4" //nolint:staticcheck // NT hashes are MD4 by definition
)

// SSHA returns an OpenLDAP {SSHA} salted SHA-1 hash of the password.
func SSHA(password string) (string, error) {
	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	h := sha1.New()
	h.Write([]byte(password))
	h.Write(salt)
	sum := append(h.Sum(nil), salt...)
	return "{SSHA}" + base64.StdEncoding.EncodeToString(sum), nil
}

// NTHash returns the Windows NT hash (MD4 over UTF-16LE) as uppercase hex,
// the format Samba stores in sambaNTPassword.
func NTHash(password string) string {
	codes := utf16.Encode([]rune(password))
	buf := make([]byte, 2*len(codes))
	for i, c := range codes {
		binary.LittleEndian.PutUint16(buf[2*i:], c)
	}
	h := md4.New()
	h.Write(buf)
	return strings.ToUpper(fmt.Sprintf("%x", h.Sum(nil)))
}

// NewDomainSID generates a random Windows domain SID (S-1-5-21-x-y-z).
func NewDomainSID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	a := binary.LittleEndian.Uint32(b[0:4])
	c := binary.LittleEndian.Uint32(b[4:8])
	d := binary.LittleEndian.Uint32(b[8:12])
	return fmt.Sprintf("S-1-5-21-%d-%d-%d", a, c, d), nil
}

// UserRID returns the algorithmic RID Samba derives for a uid (base 1000).
func UserRID(uid int) int { return 2*uid + 1000 }

// GroupRID returns the algorithmic RID for a gid.
func GroupRID(gid int) int { return 2*gid + 1001 }

// Well-known domain RIDs.
const (
	RIDDomainAdmins = 512
	RIDDomainUsers  = 513
)
