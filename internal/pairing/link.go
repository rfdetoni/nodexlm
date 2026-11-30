package pairing

import (
	"errors"
	"net/url"
)

// Link encodes a short-lived pairing invitation and explicit HTTPS endpoint.
func Link(host, invite string) (string, error) {
	endpoint, err := LANOrigin(host)
	if err != nil {
		return "", err
	}
	if _, ok := InvitationPin(invite); !ok {
		return "", errors.New("invalid pairing invitation")
	}
	params := url.Values{"host": {endpoint}, "code": {invite}}
	return "nodexlm://pair?" + params.Encode(), nil
}
