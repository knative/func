package git

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	giturls "github.com/chainguard-dev/git-urls"
	"github.com/openshift-pipelines/pipelines-as-code/pkg/formatting"

	"knative.dev/func/pkg/git/github"
	"knative.dev/func/pkg/git/gitlab"
)

const (
	GitHubProvider    = "github"
	GitLabProvider    = "gitlab"
	BitBucketProvider = "bitbucket-cloud"
)

type SupportedProviders []string

var SupportedProvidersList = SupportedProviders{GitHubProvider, GitLabProvider}

func (sp SupportedProviders) PrettyString() string {
	var b strings.Builder
	for i, v := range sp {
		if i < len(sp)-2 {
			b.WriteString(strconv.Quote(v) + ", ")
		} else if i < len(sp)-1 {
			b.WriteString(strconv.Quote(v) + " and ")
		} else {
			b.WriteString(strconv.Quote(v))
		}
	}
	return b.String()
}

// parseGitRepoURL parses standard Git transport URLs as well as SCP-style
// SSH URLs (such as git@github.com:org/repo.git).
func parseGitRepoURL(rawURL string) (*url.URL, error) {
	parsedURL, err := giturls.ParseTransport(rawURL)
	if err != nil {
		parsedURL, err = giturls.ParseScp(rawURL)
	}
	return parsedURL, err
}

func GitProviderName(rawURL string) (string, error) {
	if parsedURL, err := parseGitRepoURL(rawURL); err == nil {
		for _, label := range strings.Split(strings.ToLower(parsedURL.Hostname()), ".") {
			switch label {
			case GitHubProvider:
				return GitHubProvider, nil
			case GitLabProvider:
				return GitLabProvider, nil
			case BitBucketProvider:
				//return BitBucketProvider, nil
			}
		}
	}
	return "", fmt.Errorf("runtime for url %q is not supported, please use one of supported runtimes: %s", rawURL, SupportedProvidersList.PrettyString())
}

// RepoOwnerAndNameFromUrl for input url returns repo owner and repo name
// eg. for github.com/foo/bar returns 'foo' and 'bar'
func RepoOwnerAndNameFromUrl(rawURL string) (string, string, error) {
	targetURL := rawURL
	if parsed, err := parseGitRepoURL(rawURL); err == nil {
		// Normalize SCP/SSH URLs into path-prefixed standard URLs so
		// formatting.GetRepoOwnerFromURL can parse owner and repo uniformly.
		targetURL = (&url.URL{
			Scheme: parsed.Scheme,
			Host:   parsed.Hostname(),
			Path:   "/" + strings.TrimPrefix(parsed.Path, "/"),
		}).String()
	}

	defaultRepo, err := formatting.GetRepoOwnerFromURL(targetURL)
	if err != nil {
		return "", "", err
	}

	defaultRepo = strings.TrimSuffix(defaultRepo, "/")
	repoArr := strings.Split(defaultRepo, "/")
	if len(repoArr) != 2 {
		return "", "", fmt.Errorf("invalid repository, needs to be of format 'org-name/repo-name'")
	}
	repoOwner := repoArr[0]
	repoName := repoArr[1]

	repoName = strings.TrimSuffix(repoName, ".git")

	return repoOwner, repoName, nil
}

// newProviderClient constructs the provider webhook client for a parsed git URL.
// Overridden in unit tests.
var newProviderClient = func(providerName string, parsedURL *url.URL, personalAccessToken string) providerClient {
	switch providerName {
	case GitHubProvider:
		return github.Client{
			PersonalAccessToken: personalAccessToken,
		}
	case GitLabProvider:
		return gitlab.Client{
			BaseURL:             gitlabBaseURL(parsedURL),
			PersonalAccessToken: personalAccessToken,
		}
	default:
		return nil
	}
}

// gitlabBaseURL derives the HTTP(S) base URL for GitLab REST API calls from a
// parsed repository URL, preserving explicit HTTP(S) schemes/ports and falling
// back to https://<hostname> for SSH and SCP-style remotes.
func gitlabBaseURL(u *url.URL) string {
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.Scheme + "://" + u.Host
	}
	return "https://" + u.Hostname()
}

func CreateWebHook(ctx context.Context, gitRepoURL, webHookTarget, webHookSecret, personalAccessToken string) error {
	providerName, err := GitProviderName(gitRepoURL)
	if err != nil {
		return err
	}

	u, err := parseGitRepoURL(gitRepoURL)
	if err != nil {
		return fmt.Errorf("cannot parse git repo url: %w", err)
	}

	cli := newProviderClient(providerName, u, personalAccessToken)
	if cli == nil {
		return fmt.Errorf("unsupported git provider %q", providerName)
	}

	repoOwner, repoName, err := RepoOwnerAndNameFromUrl(gitRepoURL)
	if err != nil {
		return err
	}

	err = cli.CreateWebHook(ctx, repoOwner, repoName, webHookTarget, webHookSecret)
	if err != nil {
		return fmt.Errorf("cannot create web hook: %w", err)
	}
	return nil
}

type providerClient interface {
	CreateWebHook(ctx context.Context, repoOwner, repoName, payloadURL, webhookSecret string) error
}
