package git

import (
	"context"
	"net/url"
	"testing"

	"knative.dev/func/pkg/git/gitlab"
)

func TestGetRepoOwnerFromGHURL(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		wantOwner string
		wantName  string
		wantErr   bool
	}{
		{
			name:      "correct",
			url:       "https://gh/foo/bar",
			wantOwner: "foo",
			wantName:  "bar",
			wantErr:   false,
		},
		{
			name:      "correct with dot git suffix",
			url:       "https://gh/foo/bar.git",
			wantOwner: "foo",
			wantName:  "bar",
			wantErr:   false,
		},
		{
			name:      "correct with capital letters",
			url:       "https://gh/FOO/bar",
			wantOwner: "foo",
			wantName:  "bar",
			wantErr:   false,
		},
		{
			name:      "GitHub SCP SSH url",
			url:       "git@github.com:foo/bar.git",
			wantOwner: "foo",
			wantName:  "bar",
			wantErr:   false,
		},
		{
			name:      "GitLab SCP SSH url with uppercase",
			url:       "git@gitlab.com:FOO/bar.git",
			wantOwner: "foo",
			wantName:  "bar",
			wantErr:   false,
		},
		{
			name:      "SSH scheme url with port",
			url:       "ssh://git@gitlab.com:2222/foo/bar.git",
			wantOwner: "foo",
			wantName:  "bar",
			wantErr:   false,
		},
		{
			name:    "incorrect url",
			url:     "foobar",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotOwner, gotName, err := RepoOwnerAndNameFromUrl(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetRepoOwnerAndNameFromUrl() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if gotOwner != tt.wantOwner {
				t.Errorf("GetRepoOwnerAndNameFromUrl() gotOwner = %v, wantOwner %v", gotOwner, tt.wantOwner)
			}
			if gotName != tt.wantName {
				t.Errorf("GetRepoOwnerAndNameFromUrl() gotName = %v, wantName %v", gotName, tt.wantName)
			}
		})
	}
}

func TestGitProviderName(t *testing.T) {
	tests := []struct {
		name         string
		url          string
		wantProvider string
		wantErr      bool
	}{
		{
			name:         "GitHub",
			url:          "https://github.com/foo/bar",
			wantProvider: GitHubProvider,
			wantErr:      false,
		},
		{
			name:         "GitLab",
			url:          "https://gitlab.com/foo/bar",
			wantProvider: GitLabProvider,
			wantErr:      false,
		},
		{
			name:         "GitLab repository path contains GitHub",
			url:          "https://gitlab.com/foo/github-actions",
			wantProvider: GitLabProvider,
			wantErr:      false,
		},
		{
			name:         "GitHub repository path contains GitLab",
			url:          "https://github.com/foo/gitlab-runner",
			wantProvider: GitHubProvider,
			wantErr:      false,
		},
		{
			name:         "GitHub SSH",
			url:          "git@github.com:foo/bar.git",
			wantProvider: GitHubProvider,
			wantErr:      false,
		},
		{
			name:         "GitLab SCP repository path contains GitHub",
			url:          "git@gitlab.com:foo/github-actions.git",
			wantProvider: GitLabProvider,
			wantErr:      false,
		},
		{
			name:    "Provider name only in path - not supported",
			url:     "https://example.com/foo/github-actions",
			wantErr: true,
		},
		{
			name:    "Provider name only in username - not supported",
			url:     "https://github@example.com/foo/bar",
			wantErr: true,
		},
		{
			name:    "Provider name is not a complete host label - not supported",
			url:     "https://notgithub.example.com/foo/bar",
			wantErr: true,
		},
		{
			name:         "Uppercase GitLab host",
			url:          "https://GITLAB.COM/foo/bar",
			wantProvider: GitLabProvider,
			wantErr:      false,
		},
		{
			name: "Bitbucket Cloud - not supported",
			url:  "https://bitbucket.com/foo/bar",
			//wantProvider: BitBucketProvider,
			wantErr: true,
		},
		{
			name:         "Foo provider - not supported",
			url:          "https://foo.com/foo/bar",
			wantProvider: "",
			wantErr:      true,
		},
		{
			name:         "Empty URL - not supported",
			url:          "",
			wantProvider: "",
			wantErr:      true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotProvider, err := GitProviderName(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("ProviderGitProviderName() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if gotProvider != tt.wantProvider {
				t.Errorf("ProviderGitProviderName() gotProvider = %v, wantProvider %v", gotProvider, tt.wantProvider)
			}
		})
	}
}

type mockProviderClient struct {
	owner   string
	repo    string
	payload string
	secret  string
}

func (m *mockProviderClient) CreateWebHook(_ context.Context, repoOwner, repoName, payloadURL, webhookSecret string) error {
	m.owner = repoOwner
	m.repo = repoName
	m.payload = payloadURL
	m.secret = webhookSecret
	return nil
}

func TestCreateWebHook_URLFormats(t *testing.T) {
	tests := []struct {
		name              string
		repoURL           string
		wantProvider      string
		wantGitLabBaseURL string
		wantOwner         string
		wantRepo          string
		wantErr           bool
	}{
		{
			name:         "GitHub HTTPS",
			repoURL:      "https://github.com/foo/bar.git",
			wantProvider: GitHubProvider,
			wantOwner:    "foo",
			wantRepo:     "bar",
		},
		{
			name:         "GitHub SCP SSH",
			repoURL:      "git@github.com:foo/bar.git",
			wantProvider: GitHubProvider,
			wantOwner:    "foo",
			wantRepo:     "bar",
		},
		{
			name:         "GitHub SSH scheme",
			repoURL:      "ssh://git@github.com/foo/bar.git",
			wantProvider: GitHubProvider,
			wantOwner:    "foo",
			wantRepo:     "bar",
		},
		{
			name:              "GitLab HTTPS",
			repoURL:           "https://gitlab.com/foo/bar.git",
			wantProvider:      GitLabProvider,
			wantGitLabBaseURL: "https://gitlab.com",
			wantOwner:         "foo",
			wantRepo:          "bar",
		},
		{
			name:              "GitLab HTTP with custom port",
			repoURL:           "http://gitlab.local:8080/foo/bar.git",
			wantProvider:      GitLabProvider,
			wantGitLabBaseURL: "http://gitlab.local:8080",
			wantOwner:         "foo",
			wantRepo:          "bar",
		},
		{
			name:              "GitLab SCP SSH",
			repoURL:           "git@gitlab.com:foo/bar.git",
			wantProvider:      GitLabProvider,
			wantGitLabBaseURL: "https://gitlab.com",
			wantOwner:         "foo",
			wantRepo:          "bar",
		},
		{
			name:              "GitLab SSH scheme with custom SSH port",
			repoURL:           "ssh://git@gitlab.example.com:2222/foo/bar.git",
			wantProvider:      GitLabProvider,
			wantGitLabBaseURL: "https://gitlab.example.com",
			wantOwner:         "foo",
			wantRepo:          "bar",
		},
		{
			name:    "Unsupported provider",
			repoURL: "https://example.com/foo/bar.git",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orig := newProviderClient
			t.Cleanup(func() { newProviderClient = orig })

			var gotProvider string
			var gotGitLabBaseURL string
			mockCli := &mockProviderClient{}

			newProviderClient = func(providerName string, parsedURL *url.URL, personalAccessToken string) providerClient {
				gotProvider = providerName
				realCli := orig(providerName, parsedURL, personalAccessToken)
				if gl, ok := realCli.(gitlab.Client); ok {
					gotGitLabBaseURL = gl.BaseURL
				}
				return mockCli
			}

			err := CreateWebHook(context.Background(), tt.repoURL, "https://pac.example.com", "secret", "token")
			if (err != nil) != tt.wantErr {
				t.Fatalf("CreateWebHook() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if gotProvider != tt.wantProvider {
				t.Errorf("provider = %q, want %q", gotProvider, tt.wantProvider)
			}
			if gotGitLabBaseURL != tt.wantGitLabBaseURL {
				t.Errorf("gitlab BaseURL = %q, want %q", gotGitLabBaseURL, tt.wantGitLabBaseURL)
			}
			if mockCli.owner != tt.wantOwner || mockCli.repo != tt.wantRepo {
				t.Errorf("owner/repo = %q/%q, want %q/%q", mockCli.owner, mockCli.repo, tt.wantOwner, tt.wantRepo)
			}
			if mockCli.payload != "https://pac.example.com" || mockCli.secret != "secret" {
				t.Errorf("payload/secret = %q/%q", mockCli.payload, mockCli.secret)
			}
		})
	}
}
