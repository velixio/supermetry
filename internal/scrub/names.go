package scrub

import (
	"regexp"
	"strings"
	"unicode"
)

// This file knows the names of secrets: api_token, X-Api-Key, session.id,
// dbPassword. It is for the names of tags and attributes. To find a name inside
// a text there is secretName, which is stricter about what may stand around it.

// secretEnds are what the words of a secret's name end with. Many names join two
// words without a sign between them (accesstoken, jsessionid), so the end counts.
var secretEnds = []string{
	"token", "password", "passwords", "passwd", "pwd", "passphrase", "secret", "secrets", "credential", "credentials",
	"cookie", "cookies", "authorization", "bearer", "apikey", "privatekey", "signingkey", "encryptionkey", "accesskey",
	"secretkey", "masterkey", "licensekey", "sessionid", "sessid", "sessionkey",
	"apikeys", "privatekeys", "signingkeys", "encryptionkeys", "accesskeys", "secretkeys",
	"apitokens", "accesstokens", "authtokens", "refreshtokens", "sessiontokens",
}

// secretWords name a secret only as a whole word: bypass and compass do not.
var secretWords = map[string]struct{}{"pass": {}, "jwt": {}, "otp": {}}

// otpNames are last words after which otp is the platform of Erlang and Elixir:
// otp_release, otp_app.
var otpNames = map[string]struct{}{"release": {}, "app": {}}

// secretPairs are two words that only together name a secret.
var secretPairs = map[string]struct{}{
	"api key": {}, "private key": {}, "signing key": {}, "encryption key": {}, "access key": {},
	"api keys": {}, "private keys": {}, "signing keys": {}, "encryption keys": {}, "access keys": {},
	"master key": {}, "license key": {}, "auth key": {}, "master keys": {}, "license keys": {}, "auth keys": {},
	"session id": {}, "session key": {}, "sess id": {}, "pass word": {}, "pass phrase": {},
	"api tokens": {}, "access tokens": {}, "auth tokens": {}, "refresh tokens": {}, "session tokens": {},
}

// aboutSecret are last words that say something about a secret without being it:
// token_type, password_length, cookie_consent.
var aboutSecret = map[string]struct{}{
	"type": {}, "kind": {}, "format": {}, "algorithm": {}, "method": {}, "version": {}, "source": {}, "provider": {}, "policy": {},
	"name": {}, "count": {}, "counts": {}, "limit": {}, "limits": {}, "length": {}, "size": {}, "usage": {}, "used": {},
	"age": {}, "ttl": {}, "expired": {}, "expires": {}, "expiry": {}, "expiration": {}, "status": {}, "state": {}, "valid": {},
	"error": {}, "reason": {}, "present": {}, "missing": {}, "set": {}, "enabled": {}, "required": {}, "consent": {}, "banner": {},
	"at": {}, "in": {}, "reset": {}, "strength": {}, "changed": {}, "rate": {},
}

// maxSecretName is the longest name that is split into words. A longer one counts as
// that of a secret.
const maxSecretName = 256

// SecretName reports whether a name is that of a secret. It compares whole words,
// so author, session_count, max_tokens and geometry are not.
func SecretName(name string) bool {
	if len(name) > maxSecretName {
		return true
	}
	// Most names have none of these, and this is asked for each attribute of a log.
	lower := strings.ToLower(name)
	if !containsAny(lower, "token", "pass", "pwd", "secret", "credential", "cookie", "auth", "bearer", "key", "sess", "jwt", "otp") {
		return false
	}
	words := nameWords(name)
	if len(words) == 0 {
		return false
	}
	last := words[len(words)-1]
	if _, about := aboutSecret[last]; about {
		return false
	}
	if last == "auth" { // but not auth_user
		return true
	}
	// Without the capitals too: those of APIkey end a word in the wrong place.
	for _, word := range strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if hasSecretEnd(word) {
			return true
		}
	}
	if _, ok := otpNames[last]; ok && len(words) > 1 && words[len(words)-2] == "otp" {
		words = words[:len(words)-2]
	}
	for i, word := range words {
		if _, ok := secretWords[word]; ok || hasSecretEnd(word) {
			return true
		}
		if i > 0 {
			if _, ok := secretPairs[words[i-1]+" "+word]; ok {
				return true
			}
		}
	}
	return false
}

func hasSecretEnd(word string) bool {
	for _, end := range secretEnds {
		if strings.HasSuffix(word, end) {
			return true
		}
	}
	return false
}

// nameWords are the words of a name in lower case. A word ends at anything but a
// letter, and where camelCase starts a new one: "X-Api-Key2" and "xAPIKey" are
// x, api, key.
func nameWords(name string) []string {
	var words []string
	letters := []rune(name)
	start := 0
	add := func(end int) {
		if end > start {
			words = append(words, strings.ToLower(string(letters[start:end])))
		}
	}
	for i, r := range letters {
		if !unicode.IsLetter(r) {
			add(i)
			start = i + 1
			continue
		}
		if i > start && unicode.IsUpper(r) &&
			(!unicode.IsUpper(letters[i-1]) || i+1 < len(letters) && unicode.IsLower(letters[i+1])) {
			add(i)
			start = i
		}
	}
	add(len(letters))
	return words
}

// HidesTag reports whether only the name of a tag may be stored. The app chose
// the name on purpose, so only the names of secrets count. Whether there is a
// value stays: true, false, also as True and False, and "".
func HidesTag(name, value string) bool {
	return value != "" && !strings.EqualFold(value, "true") && !strings.EqualFold(value, "false") && SecretName(name)
}

// Tag returns the value of a tag as it may be stored, at most limit bytes long.
func Tag(name, value string, limit int) string {
	if HidesTag(name, value) {
		return "[token]"
	}
	return TagText(name, value, limit)
}

// errorCode is the value of a tag error_code that stays as it is: 0x80070005,
// -2147024891. The long digits in it would be masked otherwise.
var errorCode = regexp.MustCompile(`^-?(?:0[xX])?[0-9A-Fa-f]{1,10}$`)

// TagText scrubs and clips the value of a tag, whatever its name says about secrets.
// The value of java.version stays, see VersionField.
func TagText(name, value string, limit int) string {
	if name == "error_code" && len(value) <= limit && errorCode.MatchString(value) {
		return value
	}
	return Field(name, value, limit)
}
