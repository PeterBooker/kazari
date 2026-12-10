package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/wire"
)

type AdminPublishersCmd struct {
	List   AdminPublishersListCmd   `cmd:"" help:"List the trusted publishers."`
	Add    AdminPublishersAddCmd    `cmd:"" help:"Let the CI jobs of a repository publish to some slugs as a user."`
	Remove AdminPublishersRemoveCmd `cmd:"" help:"Remove a trusted publisher by its id; keys its jobs hold last until they expire."`
}

type AdminPublishersListCmd struct{}

func (c *AdminPublishersListCmd) Run(r *runner, cl clix.AdminAPI) error {
	all, err := cl.ListPublishers(r.Ctx)
	if err != nil {
		return err
	}
	return r.Emit(all, func(w io.Writer) error {
		tw := clix.NewTable(w)
		tw.Row("ID", "ISSUER", "REPOSITORY", "REF", "ENVIRONMENT", "USER", "SLUGS", "SCOPES", "TTL", "LAST USED")
		for _, p := range all {
			used := "-"
			if p.LastUsedAt != nil {
				used = clix.FmtTime(*p.LastUsedAt)
			}
			tw.Row(p.ID, p.Issuer, p.Repository, orAny(p.Ref), orAny(p.Environment), p.Handle, strings.Join(p.Slugs, ", "), strings.Join(p.Scopes, ", "), p.TTL, used)
		}
		return tw.Flush()
	})
}

type AdminPublishersAddCmd struct {
	Repository  string `arg:"" help:"The repository: owner/name on GitHub, the project's path on GitLab."`
	User        string `required:"" help:"The user a job's key belongs to, who owns the pages the jobs create." placeholder:"HANDLE"`
	Slugs       string `required:"" help:"The slugs the jobs may publish, comma-separated: exact slugs, or prefixes ending in *." placeholder:"PATTERNS"`
	Issuer      string `default:"github" help:"Where the CI's tokens come from: github, gitlab, or the https address of another issuer." placeholder:"ISSUER"`
	Ref         string `help:"The ref a job must run on: a full ref such as refs/heads/main, or the start of one ending in * (default: any ref)." placeholder:"REF"`
	Environment string `help:"The environment a job must run in, by its name (default: any environment or none)." placeholder:"NAME"`
	Scopes      string `help:"The scopes of a job's key, comma-separated (default: artifacts:read, artifacts:write)." placeholder:"SCOPES"`
	TTL         string `name:"ttl" help:"How long a job's key lasts, from 5m to 24h (default: 1h)." placeholder:"DURATION"`
}

func (c *AdminPublishersAddCmd) Run(r *runner, cl clix.AdminAPI) error {
	p, err := cl.AddPublisher(r.Ctx, publisher.AddBody{
		Issuer: c.Issuer, Repository: c.Repository, Ref: c.Ref, Environment: c.Environment, Handle: c.User,
		Slugs: splitList(c.Slugs), Scopes: splitList(c.Scopes), TTL: c.TTL,
	})
	if err != nil {
		return err
	}
	return r.Emit(p, func(w io.Writer) error {
		fmt.Fprintf(w, "publisher %d: jobs of %s (%s)%s publish %s as %s, with keys that last %s\n",
			p.ID, p.Repository, p.Issuer, jobConditions(p), strings.Join(p.Slugs, ", "), p.Handle, p.TTL)
		return nil
	})
}

func jobConditions(p *publisher.View) string {
	var s string
	if p.Ref != "" {
		s += " on " + p.Ref
	}
	if p.Environment != "" {
		s += " in the environment " + p.Environment
	}
	return s
}

func orAny(condition string) string {
	if condition == "" {
		return "any"
	}
	return condition
}

type AdminPublishersRemoveCmd struct {
	ID int64 `arg:"" help:"The publisher's id, from publishers list."`
}

func (c *AdminPublishersRemoveCmd) Run(r *runner, cl clix.AdminAPI) error {
	if err := cl.RemovePublisher(r.Ctx, c.ID); err != nil {
		return err
	}
	return r.Emit(wire.OK{OK: true}, func(w io.Writer) error {
		fmt.Fprintf(w, "removed publisher %d\n", c.ID)
		return nil
	})
}

type CIKeyCmd struct {
	TokenEnv string `name:"token-env" default:"KAZARI_ID_TOKEN" help:"The variable that holds the job's OIDC token, as GitLab's id_tokens sets it; a GitHub Actions job needs none." placeholder:"NAME"`
}

func (c *CIKeyCmd) Run(r *runner) error {
	s, err := r.settings()
	if err != nil {
		return err
	}
	if s.URL == "" {
		return clix.Usagef("no API URL: set --url or KAZARI_URL to https://api.<base>")
	}
	audience, err := ciAudience(s.URL)
	if err != nil {
		return err
	}
	// The job's token is a credential, and so is the key that comes back.
	if err := r.checkScheme(s.URL, "the job's token"); err != nil {
		return err
	}
	token := r.env(c.TokenEnv)
	if token == "" {
		if token, err = c.githubToken(r, audience); err != nil {
			return err
		}
	}
	r.apiURL = s.URL
	issued, err := r.newClient(s.URL, "", "", apiclient.Options{}).CIKey(r.Ctx, token)
	if err != nil {
		return err
	}
	// The runner masks one line, and takes the next as a command of its own.
	if strings.ContainsAny(issued.Key, "\r\n") {
		return errors.New("ci-key: the instance answered with a key that holds a line break")
	}
	// On stderr, where a command substitution does not catch it: the
	// runner then hides the key wherever a later step prints it.
	if r.env("GITHUB_ACTIONS") == "true" {
		fmt.Fprintf(r.Stderr, "::add-mask::%s\n", issued.Key)
	}
	return r.Emit(issued, func(w io.Writer) error {
		_, err := fmt.Fprintln(w, issued.Key)
		return err
	})
}

// ciAudience is the API's address without a path.
func ciAudience(apiURL string) (string, error) {
	u, err := url.Parse(apiURL)
	if err != nil || u.Host == "" {
		return "", clix.Usagef("API URL %q is not an address", apiURL)
	}
	// As the server writes its own address: lower case, no default port.
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		host = net.JoinHostPort(host, port)
	}
	return u.Scheme + "://" + host, nil
}

func (c *CIKeyCmd) githubToken(r *runner, audience string) (string, error) {
	requestURL, requestToken := r.env("ACTIONS_ID_TOKEN_REQUEST_URL"), r.env("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	if requestURL == "" || requestToken == "" {
		return "", clix.Usagef("no OIDC token for this job: on GitHub Actions give the job the permission id-token: write; "+
			"on GitLab CI add id_tokens with %s and aud: %s", c.TokenEnv, audience)
	}
	u, err := url.Parse(requestURL)
	if err != nil {
		return "", fmt.Errorf("ACTIONS_ID_TOKEN_REQUEST_URL: %w", err)
	}
	q := u.Query()
	q.Set("audience", audience)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(r.Ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+requestToken)
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: r.g.Timeout, Transport: r.transportFor("")}).Do(req)
	if err != nil {
		return "", fmt.Errorf("ask GitHub Actions for the job's OIDC token: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Value string `json:"value"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ask GitHub Actions for the job's OIDC token: status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.Value == "" {
		return "", fmt.Errorf("ask GitHub Actions for the job's OIDC token: the answer holds none")
	}
	return out.Value, nil
}
