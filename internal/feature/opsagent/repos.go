package opsagent

import (
	"regexp"
	"strings"
)

// Only inspect the caller's own text, never rendered history or quoted replies.
var repoMentions = []*regexp.Regexp{
	regexp.MustCompile("(?i)(?:^|[\\s(<`])(?:(?:https?://)?github[.]com/)?wafflestudio/([a-z0-9_.-]{1,100})(?:$|[^a-z0-9_.-])"),
	regexp.MustCompile("(?i)(?:^|[\\s(<`])([a-z0-9_.-]{1,100})`?(?:에서|의|에|는|은)?\\s*(?:레포|리포|저장소|커밋|풀리퀘|PR\\b|commits?\\b|repo\\b)"),
	regexp.MustCompile("(?i)(?:^|\\s)(?:레포|리포|저장소|repo)[:：]?\\s+`?([a-z0-9_.-]{1,100})(?:$|[^a-z0-9_.-])"),
}

func namedRepos(text string) []string {
	var names []string
	for _, pattern := range repoMentions {
		for _, m := range pattern.FindAllStringSubmatch(text, -1) {
			name := strings.ToLower(m[1])
			switch name {
			case "pr", "prs", "repo", "commit", "commits", "github", "wafflestudio", ".", "..", "":
				continue
			}
			names = append(names, name)
		}
	}
	return names
}
