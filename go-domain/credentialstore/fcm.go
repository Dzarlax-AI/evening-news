package credentialstore

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"regexp"
)

type FCMCredential struct {
	ProjectID   string
	ClientEmail string
	Key         *rsa.PrivateKey
}

var projectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
var accountEmail = regexp.MustCompile(`^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+\.gserviceaccount\.com$`)

// ParseFCMCredential accepts only the signing material. In particular, no
// credential field can change the destination of the assertion or push.
func ParseFCMCredential(raw []byte) (FCMCredential, error) {
	var zero FCMCredential
	var fields map[string]string
	if len(raw) > 8192 || json.Unmarshal(raw, &fields) != nil || len(fields) != 3 || hasDuplicateCredentialKey(raw) ||
		!projectID.MatchString(fields["project_id"]) || !accountEmail.MatchString(fields["client_email"]) {
		return zero, ErrInvalid
	}
	block, rest := pem.Decode([]byte(fields["private_key"]))
	if block == nil || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return zero, ErrInvalid
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	rsaKey, ok := key.(*rsa.PrivateKey)
	if err != nil || !ok || rsaKey.N.BitLen() < 2048 || rsaKey.Validate() != nil {
		return zero, ErrInvalid
	}
	return FCMCredential{ProjectID: fields["project_id"], ClientEmail: fields["client_email"], Key: rsaKey}, nil
}
