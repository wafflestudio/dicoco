package githubauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reader keeps its read-only installation token separate from the gh credentials.
type Reader struct {
	app     *App
	mu      sync.Mutex
	token   string
	expires time.Time
}

func (a *App) Reader() *Reader { return &Reader{app: a} }

func (r *Reader) credential(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Until(r.expires) < 5*time.Minute {
		token, expires, err := r.app.installationToken(ctx, "read")
		if err != nil {
			return "", err
		}
		r.token, r.expires = token, expires
	}
	return r.token, nil
}

type Query struct {
	Resource string
	Repo     string
	Author   string
	SHA      string
	Since    string
	Until    string
	State    string
	Page     int
}

var repoName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,100}$`)

func (q Query) endpoint() (string, error) {
	v := url.Values{"per_page": {"20"}}
	if q.Page < 0 {
		return "", errors.New("invalid page")
	}
	if q.Page > 0 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	if q.Resource != "commits" && q.Resource != "commit_count" && (q.Author != "" || q.SHA != "" || q.Since != "" || q.Until != "") {
		return "", errors.New("commit filters require commits or commit_count")
	}
	if q.State != "" && q.Resource != "pulls" {
		return "", errors.New("state requires pulls")
	}
	if !repoName.MatchString(q.Repo) || q.Repo == "." || q.Repo == ".." {
		return "", errors.New("invalid repository name")
	}
	path := "/repos/" + Organization + "/" + q.Repo
	switch q.Resource {
	case "commits", "commit_count":
		path += "/commits"
		if q.Resource == "commit_count" {
			if q.Page > 1 {
				return "", errors.New("omit page for counts")
			}
			v.Set("per_page", "1")
		}
		if q.SHA != "" {
			v.Set("sha", q.SHA)
		}
		if q.Author != "" {
			v.Set("author", q.Author)
		}
		for k, s := range map[string]string{"since": q.Since, "until": q.Until} {
			if s != "" {
				t, err := time.Parse(time.RFC3339, s)
				if err != nil {
					return "", err
				}
				v.Set(k, t.UTC().Format(time.RFC3339))
			}
		}
	case "pulls":
		path += "/pulls"
		switch q.State {
		case "":
			v.Set("state", "open")
		case "open", "closed", "all":
			v.Set("state", q.State)
		default:
			return "", errors.New("invalid pull request state")
		}
	default:
		return "", errors.New("unknown GitHub resource")
	}
	return path + "?" + v.Encode(), nil
}

// With per_page=1 the final page number equals the number of matching commits.
func count(link string, n int) (int, error) {
	if link == "" {
		return n, nil
	}
	for _, part := range strings.Split(link, ",") {
		raw, rel, ok := strings.Cut(strings.TrimSpace(part), ">;")
		if !ok || strings.TrimSpace(rel) != `rel="last"` {
			continue
		}
		u, err := url.Parse(strings.TrimPrefix(raw, "<"))
		if err == nil {
			last, err := strconv.Atoi(u.Query().Get("page"))
			if err == nil && last > 0 {
				return last, nil
			}
		}
	}
	return 0, errors.New("GitHub did not provide a final page; count unknown")
}

type item struct {
	Title        string
	HTMLURL      string `json:"html_url"`
	Number       int
	State        string
	User, Author struct{ Login string }
	Commit       struct {
		Message string
		Author  struct{ Date string }
	}
}

func (r *Reader) Read(ctx context.Context, q Query) (string, error) {
	path, err := q.endpoint()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	token, err := r.credential(ctx)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.app.baseURL+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := r.app.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub %s: HTTP %d", q.Resource, resp.StatusCode)
	}
	var rows []item
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rows); err != nil {
		return "", err
	}
	link := resp.Header.Get("Link")
	if q.Resource == "commit_count" {
		n, err := count(link, len(rows))
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("commit_count=%d", n), nil
	}
	var out strings.Builder
	for _, row := range rows {
		switch q.Resource {
		case "pulls":
			fmt.Fprintf(&out, "#%d %s %s %.180s %s\n", row.Number, row.State, row.User.Login, row.Title, row.HTMLURL)
		case "commits":
			title, _, _ := strings.Cut(row.Commit.Message, "\n")
			fmt.Fprintf(&out, "%s %s %.180s %s\n", row.Commit.Author.Date, row.Author.Login, title, row.HTMLURL)
		}
	}
	fmt.Fprintf(&out, "items=%d has_next=%t", len(rows), strings.Contains(link, `rel="next"`))
	return out.String(), nil
}
