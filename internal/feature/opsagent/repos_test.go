package opsagent

import (
	"slices"
	"testing"
)

func TestNamedRepos(t *testing.T) {
	for _, text := range []string{"<@123> dicoco 커밋 수", "이번 주 Dicoco 레포에서", "https://github.com/wafflestudio/dicoco/pull/10", "wafflestudio/dicoco", "레포: dicoco"} {
		if !slices.Contains(namedRepos(text), "dicoco") {
			t.Errorf("missing repo in %q", text)
		}
	}
	for _, text := range []string{"이번 주 커밋 몇 개야?", "그 레포 PR 봐줘", "https://github.com/other/dicoco 커밋", "other/dicoco 레포", "PR 몇 개야?", "오늘 회의 언제야?"} {
		if names := namedRepos(text); len(names) > 0 {
			t.Errorf("unexpected repos %v in %q", names, text)
		}
	}
}
