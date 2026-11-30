// SPDX-License-Identifier: AGPL-3.0-only
package pairing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const invitationPrefix = "v2."

// InvitationPin parses the certificate pin from an out-of-band invitation.
func InvitationPin(invitation string) (string, bool) {
	if len(invitation) != len(invitationPrefix)+43+1+64 || !strings.HasPrefix(invitation, invitationPrefix) {
		return "", false
	}
	token, pin, ok := strings.Cut(invitation[len(invitationPrefix):], ".")
	if !ok || len(token) != 43 || len(pin) != 64 {
		return "", false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return "", false
	}
	if _, err := hex.DecodeString(pin); err != nil || strings.ToLower(pin) != pin {
		return "", false
	}
	return pin, true
}

// IssueInvitation is called under the coordinator lock by the authenticated
// console. The current code prevents a stale console from issuing a new invite.
func (p *Session) IssueInvitation(code string) (string, time.Time, error) {
	if !p.open() || !p.matchesCode(code) {
		return "", time.Time{}, errors.New("pairing session expired or replaced")
	}
	now := time.Now()
	for digest, until := range p.invitations {
		if !now.Before(until) {
			delete(p.invitations, digest)
		}
	}
	if len(p.invitations) >= 16 {
		return "", time.Time{}, errors.New("too many outstanding invitations")
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", time.Time{}, err
	}
	invite := invitationPrefix + base64.RawURLEncoding.EncodeToString(secret[:]) + "." + hex.EncodeToString(p.fingerprint[:])
	if p.invitations == nil {
		p.invitations = make(map[[32]byte]time.Time)
	}
	until := now.Add(2 * time.Minute)
	if p.expires.Before(until) {
		until = p.expires
	}
	p.invitations[sha256.Sum256([]byte(invite))] = until
	return invite, until, nil
}

// UseInvitation consumes an invitation under the coordinator lock.
func (p *Session) UseInvitation(invite string) bool {
	if !p.open() {
		return false
	}
	digest := sha256.Sum256([]byte(invite))
	until := p.invitations[digest]
	delete(p.invitations, digest)
	if !time.Now().Before(until) {
		return false
	}
	p.joined++
	return true
}

// EnrollmentPin selects out-of-band trust for invitations and programmatic
// offer verification for short-code enrollment.
func EnrollmentPin(ctx context.Context, endpoint, code, expected string) (string, error) {
	if pin, ok := InvitationPin(code); ok {
		if expected != "" && !strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(expected), ":", ""), pin) {
			return "", errors.New("invitation certificate differs from trusted fingerprint")
		}
		return pin, nil
	}
	if !ValidCode(Normalize(code)) {
		return "", errors.New("invalid pairing code or invitation")
	}
	offer, cert, err := FetchUntrustedOffer(ctx, endpoint)
	if err != nil {
		return "", err
	}
	if expected != "" {
		if err := VerifyFingerprint(cert, expected); err != nil {
			return "", err
		}
	}
	if err := VerifyOffer(code, offer, cert); err != nil {
		return "", err
	}
	sum := sha256.Sum256(cert)
	return hex.EncodeToString(sum[:]), nil
}
