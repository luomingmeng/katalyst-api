package v1alpha1

import (
	"fmt"
	"strings"
)

const (
	// SystemEvictionTriggerWorkloadMemPSI requires the cgroup v2 workload PSI
	// detector to reach its actionEviction duration.
	SystemEvictionTriggerWorkloadMemPSI = "workload-mem-psi"
	// SystemEvictionTriggerSystemKswapdSteal requires the kswapd steal rate
	// detector to stay above its rate threshold for the configured duration.
	SystemEvictionTriggerSystemKswapdSteal = "system-kswapd-steal"
	// SystemEvictionPolicyDisabled is a reserved operand that is always false.
	SystemEvictionPolicyDisabled = "disabled"
	// DefaultSystemEvictionPolicy keeps the pre-existing workload PSI escalation.
	DefaultSystemEvictionPolicy = SystemEvictionTriggerWorkloadMemPSI
)

const (
	systemEvictionPolicyMaxLength = 512
	systemEvictionPolicyMaxDepth  = 16
	systemEvictionPolicyMaxSource = 8
)

// SystemEvictionPolicyExpr is a parsed, reusable expression. It is immutable
// after construction, so callers may share it across goroutines.
// +k8s:deepcopy-gen=false
type SystemEvictionPolicyExpr struct {
	root *systemPolicyNode
}

type systemPolicyOp uint8

const (
	systemPolicyAtom systemPolicyOp = iota
	systemPolicyAnd
	systemPolicyOr
	systemPolicyLiteral
)

type systemPolicyNode struct {
	op          systemPolicyOp
	source      string
	literal     bool
	left, right *systemPolicyNode
}

// ParseSystemEvictionPolicy validates and compiles the expression so that an
// invalid policy is rejected before it can be published.
func ParseSystemEvictionPolicy(expr string) (*SystemEvictionPolicyExpr, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, fmt.Errorf("system eviction policy is empty")
	}
	if len(expr) > systemEvictionPolicyMaxLength {
		return nil, fmt.Errorf("system eviction policy exceeds %d bytes", systemEvictionPolicyMaxLength)
	}
	p := &systemPolicyParser{src: expr}
	root, err := p.parseOr(0)
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos != len(p.src) {
		return nil, fmt.Errorf("unexpected %q at offset %d", p.src[p.pos:], p.pos)
	}
	return &SystemEvictionPolicyExpr{root: root}, nil
}

// Sources returns the detectors referenced by the expression, de-duplicated and
// in first-appearance order. Only these detectors need to be executed.
func (e *SystemEvictionPolicyExpr) Sources() []string {
	if e == nil || e.root == nil {
		return nil
	}
	seen := make(map[string]bool, systemEvictionPolicyMaxSource)
	out := make([]string, 0, systemEvictionPolicyMaxSource)
	var walk func(*systemPolicyNode)
	walk = func(n *systemPolicyNode) {
		if n == nil {
			return
		}
		if n.op == systemPolicyAtom && !seen[n.source] {
			seen[n.source] = true
			out = append(out, n.source)
		}
		walk(n.left)
		walk(n.right)
	}
	walk(e.root)
	return out
}

// Matches evaluates the expression. A detector that is not reported by hit
// (disabled, unsupported or failed in this cycle) evaluates to false.
func (e *SystemEvictionPolicyExpr) Matches(hit func(source string) bool) bool {
	if e == nil || e.root == nil || hit == nil {
		return false
	}
	return e.root.eval(hit)
}

func (n *systemPolicyNode) eval(hit func(string) bool) bool {
	switch n.op {
	case systemPolicyAtom:
		return hit(n.source)
	case systemPolicyLiteral:
		return n.literal
	case systemPolicyAnd:
		// Short-circuit keeps a failing source from running the second branch.
		return n.left.eval(hit) && n.right.eval(hit)
	case systemPolicyOr:
		return n.left.eval(hit) || n.right.eval(hit)
	}
	return false
}

type systemPolicyParser struct {
	src string
	pos int
}

func (p *systemPolicyParser) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *systemPolicyParser) parseOr(depth int) (*systemPolicyNode, error) {
	left, err := p.parseAnd(depth)
	if err != nil {
		return nil, err
	}
	for {
		p.skipSpace()
		if !strings.HasPrefix(p.src[p.pos:], "||") {
			return left, nil
		}
		p.pos += 2
		right, err := p.parseAnd(depth)
		if err != nil {
			return nil, err
		}
		left = &systemPolicyNode{op: systemPolicyOr, left: left, right: right}
	}
}

func (p *systemPolicyParser) parseAnd(depth int) (*systemPolicyNode, error) {
	left, err := p.parseTerm(depth)
	if err != nil {
		return nil, err
	}
	for {
		p.skipSpace()
		if !strings.HasPrefix(p.src[p.pos:], "&&") {
			return left, nil
		}
		p.pos += 2
		right, err := p.parseTerm(depth)
		if err != nil {
			return nil, err
		}
		left = &systemPolicyNode{op: systemPolicyAnd, left: left, right: right}
	}
}

func (p *systemPolicyParser) parseTerm(depth int) (*systemPolicyNode, error) {
	if depth > systemEvictionPolicyMaxDepth {
		return nil, fmt.Errorf("system eviction policy nests deeper than %d", systemEvictionPolicyMaxDepth)
	}
	p.skipSpace()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("system eviction policy ends with a missing operand")
	}
	if p.src[p.pos] == '(' {
		p.pos++
		node, err := p.parseOr(depth + 1)
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return nil, fmt.Errorf("system eviction policy misses a closing parenthesis")
		}
		p.pos++
		return node, nil
	}
	if p.src[p.pos] == ')' {
		return nil, fmt.Errorf("system eviction policy has an unexpected ')' at offset %d", p.pos)
	}
	ident := p.scanIdent()
	switch ident {
	case SystemEvictionTriggerWorkloadMemPSI, SystemEvictionTriggerSystemKswapdSteal:
		return &systemPolicyNode{op: systemPolicyAtom, source: ident}, nil
	case SystemEvictionPolicyDisabled:
		return &systemPolicyNode{op: systemPolicyLiteral}, nil
	case "":
		return nil, fmt.Errorf("system eviction policy has an invalid operand at offset %d", p.pos)
	default:
		return nil, fmt.Errorf("unsupported system eviction trigger %q", ident)
	}
}

func (p *systemPolicyParser) scanIdent() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' {
			p.pos++
			continue
		}
		break
	}
	return p.src[start:p.pos]
}
