package profile

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// Match tiers mirror CU_PROFILE_MATCH_TIERS.
const (
	TierDefault = 0
	TierProcess = 10
	TierWindow  = 20
	TierURL     = 30
)

// WindowTarget is the runtime identity used for matching. It never triggers a
// provider probe.
type WindowTarget struct {
	Exe         string
	Process     string
	WindowClass string
	WindowTitle string
	URL         string
	Domain      string
}

// MatchScore is a successful match result.
type MatchScore struct {
	Tier        int
	Specificity int
}

// Resolution is the profile selected for a target.
type Resolution struct {
	Kind             string // "app" or "default"
	ID               string
	Version          int
	Tier             int
	Specificity      int
	DocumentRevision int
	App              *AppProfile
	Default          *DefaultProfile
}

func processIdentity(value string) string {
	normalized := strings.ReplaceAll(value, "\\", "/")
	base := filepath.Base(normalized)
	if base == "." || base == "/" {
		base = value
	}
	return strings.ToLower(strings.TrimSpace(base))
}

func globToRegExp(pattern string) *regexp.Regexp {
	escaped := regexp.QuoteMeta(strings.TrimSpace(pattern))
	escaped = strings.ReplaceAll(escaped, `\*`, `.*`)
	return regexp.MustCompile(`(?i)^` + escaped + `$`)
}

func globMatch(pattern, value string) bool {
	return globToRegExp(pattern).MatchString(value)
}

func hostnameFromURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func targetHostname(target WindowTarget) string {
	if strings.TrimSpace(target.Domain) != "" {
		return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(target.Domain)), ".")
	}
	return hostnameFromURL(target.URL)
}

func domainMatch(pattern, hostname string) bool {
	normalized := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pattern)), ".")
	if strings.Contains(normalized, "*") {
		return globMatch(normalized, hostname)
	}
	return hostname == normalized || strings.HasSuffix(hostname, "."+normalized)
}

// Score evaluates a match against a target. Every configured group must match;
// values inside one group are OR. A nil result means no match.
func Score(match Match, target WindowTarget) *MatchScore {
	tier := TierDefault
	specificity := 0

	exePatterns := append(append([]string{}, match.Exe...), match.Process...)
	if len(exePatterns) > 0 {
		var identities []string
		for _, value := range []string{target.Exe, target.Process} {
			if strings.TrimSpace(value) != "" {
				identities = append(identities, processIdentity(value))
			}
		}
		if len(identities) == 0 {
			return nil
		}
		matched := false
		for _, pattern := range exePatterns {
			wanted := processIdentity(pattern)
			for _, identity := range identities {
				if identity == wanted {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return nil
		}
		if tier < TierProcess {
			tier = TierProcess
		}
		if len(match.Exe) > 0 {
			specificity++
		}
		if len(match.Process) > 0 {
			specificity++
		}
	}

	if len(match.WindowClass) > 0 {
		if target.WindowClass == "" {
			return nil
		}
		matched := false
		for _, pattern := range match.WindowClass {
			if strings.EqualFold(pattern, target.WindowClass) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		if tier < TierWindow {
			tier = TierWindow
		}
		specificity++
	}

	if len(match.WindowTitle) > 0 {
		if target.WindowTitle == "" {
			return nil
		}
		title := strings.ToLower(target.WindowTitle)
		matched := false
		for _, pattern := range match.WindowTitle {
			if strings.Contains(title, strings.ToLower(pattern)) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		if tier < TierWindow {
			tier = TierWindow
		}
		specificity++
	}

	if len(match.URL) > 0 {
		if target.URL == "" {
			return nil
		}
		matched := false
		for _, pattern := range match.URL {
			if globMatch(pattern, target.URL) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		if tier < TierURL {
			tier = TierURL
		}
		specificity++
	}

	if len(match.Domain) > 0 {
		hostname := targetHostname(target)
		if hostname == "" {
			return nil
		}
		matched := false
		for _, pattern := range match.Domain {
			if domainMatch(pattern, hostname) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		if tier < TierURL {
			tier = TierURL
		}
		specificity++
	}

	if specificity == 0 {
		return nil
	}
	return &MatchScore{Tier: tier, Specificity: specificity}
}

// Resolve picks URL/domain > window class/title > process/exe > default. Ties
// keep declaration order.
func Resolve(document Document, target WindowTarget) Resolution {
	bestIndex := -1
	var best *MatchScore

	for index := range document.Apps {
		app := &document.Apps[index]
		score := Score(app.Match, target)
		if score == nil {
			continue
		}
		if best == nil || score.Tier > best.Tier || (score.Tier == best.Tier && score.Specificity > best.Specificity) {
			best = score
			bestIndex = index
		}
	}

	if best != nil && bestIndex >= 0 {
		app := document.Apps[bestIndex]
		appCopy := app
		return Resolution{
			Kind:             "app",
			ID:               app.ID,
			Version:          app.Version,
			Tier:             best.Tier,
			Specificity:      best.Specificity,
			DocumentRevision: document.Revision,
			App:              &appCopy,
		}
	}

	def := document.Default
	defCopy := def
	return Resolution{
		Kind:             "default",
		ID:               "default",
		Version:          def.Version,
		Tier:             TierDefault,
		Specificity:      0,
		DocumentRevision: document.Revision,
		Default:          &defCopy,
	}
}
