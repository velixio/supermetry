package oidc

import "net/url"

const maxQuery = 16 << 10

// Largest accepted values of the response parameters.
var responseLimits = map[string]int{"code": 8 << 10, "state": 256, "iss": maxURLLength, "error": 256}

type response struct {
	code, state, issuer, failure string
	hasIssuer                    bool
}

// parseResponse reads the query of the callback. Repeated parameters are
// refused, because two readers could pick different ones.
func parseResponse(rawQuery string) (response, error) {
	refused := fail(StepCallback, ClassCallback)
	if len(rawQuery) > maxQuery {
		return response{}, refused
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return response{}, refused
	}
	for name, limit := range responseLimits {
		if found := values[name]; len(found) > 1 || len(found) == 1 && len(found[0]) > limit {
			return response{}, refused
		}
	}
	result := response{
		code: values.Get("code"), state: values.Get("state"), issuer: values.Get("iss"), failure: values.Get("error"),
		hasIssuer: values.Has("iss"),
	}
	if result.state == "" || (result.code == "") == (result.failure == "") {
		return response{}, refused
	}
	return result, nil
}

func responseError(code string) error {
	if code == "access_denied" {
		return fail(StepCallback, ClassDenied)
	}
	return fail(StepCallback, ClassProvider)
}
