// Package validate проверяет общие для сервисов движка форматы данных.
package validate

import (
	"encoding/base64"
	"encoding/binary"
	"net"
	"net/url"
	"regexp"
	"strings"
)

var (
	uuid  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	sha   = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	dns   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	image = regexp.MustCompile(`^((([a-zA-Z0-9-]+\.)+[a-zA-Z0-9-]+|localhost)(:[0-9]+)?|[a-zA-Z0-9-]+:[0-9]+|\[[0-9a-fA-F:]+\](:[0-9]+)?)` +
		`(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)+(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?` +
		`@(sha256:[0-9a-f]{64}|sha384:[0-9a-f]{96}|sha512:[0-9a-f]{128})$`)
)

func UUID(id string) bool            { return uuid.MatchString(id) }
func SHA(value string) bool          { return sha.MatchString(value) }
func ImageReference(ref string) bool { return image.MatchString(ref) }
func DNSName(name string) bool       { return len(name) <= 253 && dns.MatchString(name) }

func Hostname(name string) bool {
	if !strings.Contains(name, ".") || strings.ContainsFunc(name, func(c rune) bool { return c > 127 }) {
		return false
	}
	return DNSName(strings.ToLower(name))
}

func RepositoryURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.ContainsAny(raw, "?#") ||
		u.Opaque != "" || u.Path == "" || u.Path == "/" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := u.Hostname()
	return Hostname(host) && !strings.HasSuffix(strings.ToLower(host), ".localhost") && net.ParseIP(host) == nil
}

// В Sealed Secrets перед зашифрованным ключом записана его длина, в конце сообщения — тег GCM.
func SealedValue(value string) bool {
	data, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(data) < 2 {
		return false
	}
	keySize := int(binary.BigEndian.Uint16(data))
	return keySize >= 128 && len(data) >= 2+keySize+16
}
