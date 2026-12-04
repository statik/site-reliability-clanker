package gcppermtable

import (
	"strings"
	"unicode"
)

// truth is a value of three-valued logic: a condition that the check cannot evaluate is
// maybe.
type truth int8

const (
	no truth = iota
	maybe
	yes
)

func and(a, b truth) truth { return min(a, b) }
func or(a, b truth) truth  { return max(a, b) }
func not(a truth) truth    { return yes - a }

// resourceName is the name that IAM Conditions see as resource.name: the full resource name
// without its service host, such as projects/_/buckets/state/objects/env/10-network.tfstate.
// "" is the project.
func resourceName(fullName, project string) string {
	if fullName == "" {
		return "projects/" + project
	}
	_, name, found := strings.Cut(strings.TrimPrefix(fullName, "//"), "/")
	if !found {
		return fullName
	}
	return name
}

// evaluate tells whether a condition of a binding holds for a resource name. It knows the
// comparisons of resource.name (==, !=, startsWith, endsWith) joined with &&, || and !, and
// takes each comparison of request.time as true: a grant window counts as open. A name that
// ends with * stands for each name with that prefix. Any other expression is maybe.
func evaluate(expression, name string) truth {
	p := &conditionParser{tokens: tokenize(expression), name: name}
	value := p.or()
	if p.failed || p.position != len(p.tokens) {
		return maybe
	}
	return value
}

type conditionParser struct {
	tokens   []string
	position int
	name     string
	failed   bool
}

func (p *conditionParser) peek() string {
	if p.position < len(p.tokens) {
		return p.tokens[p.position]
	}
	return ""
}

func (p *conditionParser) next() string {
	token := p.peek()
	p.position++
	return token
}

func (p *conditionParser) expect(token string) {
	if p.next() != token {
		p.failed = true
	}
}

func (p *conditionParser) or() truth {
	value := p.and()
	for p.peek() == "||" {
		p.next()
		value = or(value, p.and())
	}
	return value
}

func (p *conditionParser) and() truth {
	value := p.unary()
	for p.peek() == "&&" {
		p.next()
		value = and(value, p.unary())
	}
	return value
}

func (p *conditionParser) unary() truth {
	switch p.peek() {
	case "!":
		p.next()
		return not(p.unary())
	case "(":
		p.next()
		value := p.or()
		p.expect(")")
		return value
	}
	return p.comparison()
}

// comparison reads one comparison of resource.name or of request.time.
func (p *conditionParser) comparison() truth {
	switch subject := p.next(); subject {
	case "request.time":
		p.next()
		p.expect("timestamp")
		p.argument()
		return yes
	case "resource.name.startsWith", "resource.name.endsWith":
		return p.nameMethod(strings.TrimPrefix(subject, "resource.name."), p.argument())
	case "resource.name":
		operator := p.next()
		literal := p.literal()
		if operator != "==" && operator != "!=" {
			p.failed = true
		}
		value := nameEquals(p.name, literal)
		if operator == "!=" {
			return not(value)
		}
		return value
	}
	p.failed = true
	return maybe
}

func (p *conditionParser) argument() string {
	p.expect("(")
	literal := p.literal()
	p.expect(")")
	return literal
}

func (p *conditionParser) literal() string {
	token := p.next()
	if len(token) < 2 || token[0] != '"' {
		p.failed = true
		return ""
	}
	return token[1 : len(token)-1]
}

func (p *conditionParser) nameMethod(method, literal string) truth {
	prefix, wildcard := strings.CutSuffix(p.name, "*")
	if method == "endsWith" {
		if wildcard {
			return maybe
		}
		return truthOf(strings.HasSuffix(p.name, literal))
	}
	switch {
	case strings.HasPrefix(prefix, literal):
		return yes
	case wildcard && strings.HasPrefix(literal, prefix):
		return maybe
	}
	return no
}

// nameEquals compares a name, which may end with *, with a literal.
func nameEquals(name, literal string) truth {
	prefix, wildcard := strings.CutSuffix(name, "*")
	switch {
	case !wildcard:
		return truthOf(name == literal)
	case strings.HasPrefix(literal, prefix):
		return maybe
	}
	return no
}

func truthOf(value bool) truth {
	if value {
		return yes
	}
	return no
}

// tokenize splits a condition into string literals, operators, parentheses and dotted
// names, such as resource.name.startsWith.
func tokenize(expression string) []string {
	var tokens []string
	for i := 0; i < len(expression); {
		c := rune(expression[i])
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '"':
			end := strings.IndexByte(expression[i+1:], '"')
			if end < 0 {
				return append(tokens, expression[i:])
			}
			tokens = append(tokens, expression[i:i+end+2])
			i += end + 2
		case strings.ContainsRune("()!,", c) && !strings.HasPrefix(expression[i:], "!="):
			tokens = append(tokens, string(c))
			i++
		default:
			token := wordAt(expression[i:])
			tokens = append(tokens, token)
			i += len(token)
		}
	}
	return tokens
}

// wordAt returns the operator or the dotted name at the start of text.
func wordAt(text string) string {
	for _, operator := range []string{"&&", "||", "==", "!=", ">=", "<=", ">", "<"} {
		if strings.HasPrefix(text, operator) {
			return operator
		}
	}
	end := strings.IndexFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '_'
	})
	if end <= 0 {
		return text[:1]
	}
	return text[:end]
}
