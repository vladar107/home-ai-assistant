package oauth

import (
	"net/http"
	"strings"
)

// Scopes is nil when the challenge names none.
type Bearer struct {
	ResourceMetadata string
	Scopes           []string
	Error            string
}

func BearerChallenge(header http.Header) (Bearer, bool) {
	for _, value := range header.Values("WWW-Authenticate") {
		for _, challenge := range parseChallenges(value) {
			if !strings.EqualFold(challenge.scheme, "Bearer") {
				continue
			}
			return Bearer{
				ResourceMetadata: challenge.params["resource_metadata"],
				Scopes:           scopeList(challenge.params["scope"]),
				Error:            challenge.params["error"],
			}, true
		}
	}
	return Bearer{}, false
}

func scopeList(value string) []string {
	if scopes := strings.Fields(value); len(scopes) > 0 {
		return scopes
	}
	return nil
}

// A token68 credential is dropped, since no scheme this package reads uses one.
type challenge struct {
	scheme string
	params map[string]string
}

// A challenge that breaks the syntax ends the parse of that value, keeping the challenges before
// it.
func parseChallenges(value string) []challenge {
	p := challengeParser{input: value}
	var challenges []challenge
	for {
		p.skip(", \t")
		if p.done() {
			return challenges
		}
		scheme := p.token()
		if scheme == "" {
			return challenges
		}
		current := challenge{scheme: scheme, params: map[string]string{}}
		if !p.params(&current) {
			return challenges
		}
		challenges = append(challenges, current)
	}
}

type challengeParser struct {
	input string
	at    int
}

func (p *challengeParser) done() bool { return p.at >= len(p.input) }

func (p *challengeParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.input[p.at]
}

func (p *challengeParser) skip(set string) {
	for !p.done() && strings.IndexByte(set, p.input[p.at]) >= 0 {
		p.at++
	}
}

func (p *challengeParser) token() string {
	start := p.at
	for !p.done() && isTokenChar(p.input[p.at]) {
		p.at++
	}
	return p.input[start:p.at]
}

func (p *challengeParser) params(current *challenge) bool {
	p.skip(" \t")
	p.skipToken68()
	for {
		p.skip(", \t")
		if p.done() {
			return true
		}
		start := p.at
		name := p.token()
		if name == "" {
			return false
		}
		p.skip(" \t")
		if p.peek() != '=' {
			p.at = start
			return true
		}
		p.at++
		p.skip(" \t")
		var value string
		if p.peek() == '"' {
			quoted, ok := p.quoted()
			if !ok {
				return false
			}
			value = quoted
		} else {
			value = p.token()
		}
		name = strings.ToLower(name)
		if _, seen := current.params[name]; !seen {
			current.params[name] = value
		}
	}
}

// A token68, such as "abc+/==", stands alone and ends at a comma or the end of the input.
func (p *challengeParser) skipToken68() {
	end := p.at
	for end < len(p.input) && isToken68Char(p.input[end]) {
		end++
	}
	if end == p.at {
		return
	}
	for end < len(p.input) && p.input[end] == '=' {
		end++
	}
	if rest := strings.TrimLeft(p.input[end:], " \t"); rest == "" || rest[0] == ',' {
		p.at = end
	}
}

func (p *challengeParser) quoted() (string, bool) {
	p.at++
	var value strings.Builder
	for !p.done() {
		c := p.input[p.at]
		p.at++
		switch c {
		case '"':
			return value.String(), true
		case '\\':
			if p.done() {
				return "", false
			}
			value.WriteByte(p.input[p.at])
			p.at++
		default:
			value.WriteByte(c)
		}
	}
	return "", false
}

func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func isToken68Char(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("-._~+/", c) >= 0
}
