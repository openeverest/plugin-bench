package api

import (
	"errors"
	"net/http"
	"strings"
)

// delegatedTokenHeader carries, on every request core's plugin proxy forwards
// for a signed-in user, the delegated user token core mints for that request.
// The proxy drops any value the caller sent, and never forwards the caller's
// Authorization header.
const delegatedTokenHeader = "OpenEverest-Delegated-Token"

// extractBearerToken returns the token to call the OpenEverest API with for
// the caller: the delegated user token from core's plugin proxy, or, for a
// request that did not come through the proxy (such as one through a
// port-forward during development), its single Bearer authorization token. It
// checks the format only; OpenEverest verifies the token and target access.
func extractBearerToken(r *http.Request) (string, error) {
	if values := r.Header.Values(delegatedTokenHeader); len(values) > 0 {
		if len(values) == 1 {
			if token := strings.TrimSpace(values[0]); token != "" && !strings.ContainsAny(token, " \t") {
				return token, nil
			}
		}
		return "", errors.New("a single delegated user token is required")
	}
	values := r.Header.Values("Authorization")
	if len(values) == 1 {
		parts := strings.Fields(values[0])
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return parts[1], nil
		}
	}
	return "", errors.New("a single Bearer authorization token is required")
}
