package secretscan

// rule is one gitleaks content rule; rules_gen.go holds them.
type rule struct {
	id          string
	regex       string
	keywords    []string
	allowlists  []allowlist
	entropy     float64
	secretGroup int
}

// allowlist holds a finding back when one of its regexes matches its target
// or the lowercased secret contains one of its stopwords.
type allowlist struct {
	target    string // "" for the secret, targetMatch or targetLine
	regexes   []string
	stopwords []string
}

const (
	targetMatch = "match"
	targetLine  = "line"
)
