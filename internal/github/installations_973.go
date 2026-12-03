package github

// GitHub #973 (github-app-channel design, the 2026-12-01 multi-App
// amendment, item 5): the reconciler's view of the App on GitHub, so a lost
// installation event is caught up within one period.

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// listPerPage is GitHub's largest page for both listings.
	listPerPage = 100
	// maxListPages bounds one listing: 100 pages of 100 is far beyond any
	// installation this daemon serves, and a runaway stops there, incomplete.
	maxListPages = 100
	// maxListResponseBytes caps one page: a repository object runs to about
	// 6 KiB, so a 100-item page is under 1 MiB.
	maxListResponseBytes = 2 << 20
)

// AppListing is what one listing saw. Installations maps each installation
// id to its repositories (owner/name, as GitHub spells them). Failed names
// the installations whose repositories could not be listed completely;
// Complete is true only when every call answered and every page was read.
// A caller may bind from a partial listing but unbind only from a complete
// one (review 0559 F1).
type AppListing struct {
	// AppID is the listed App (GitHub #975): the reconciler's caught-up
	// events carry it, and it judges only that App's bindings.
	AppID         int64
	Installations map[int64][]string
	// Accounts is each installation's account login (GitHub #972); an
	// installation missing here was listed with no account.
	Accounts map[int64]string
	Failed   map[int64]bool
	Complete bool
}

// ListAppInstallations lists the App's installations (App JWT) and each
// one's repositories (an installation token minted for the listing). An
// error means the App-level listing failed and nothing may be concluded.
func ListAppInstallations(ctx context.Context, httpClient *http.Client, apiBaseURL string, appID int64, key *rsa.PrivateKey) (AppListing, error) {
	out := AppListing{AppID: appID, Installations: map[int64][]string{}, Failed: map[int64]bool{}, Accounts: map[int64]string{}}
	if apiBaseURL == "" {
		apiBaseURL = defaultAPIBaseURL
	}
	jwt, err := signJWT(appID, key, time.Now())
	if err != nil {
		return out, err
	}
	var ids []int64
	for page := 1; ; page++ {
		if page > maxListPages {
			return out, fmt.Errorf("github-app: installations listing exceeds %d pages", maxListPages)
		}
		var items []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
			} `json:"account"`
		}
		if err := getJSON(ctx, httpClient, fmt.Sprintf("%s/app/installations?per_page=%d&page=%d", apiBaseURL, listPerPage, page), "Bearer "+jwt, &items); err != nil {
			return out, fmt.Errorf("github-app: list installations: %w", err)
		}
		for _, it := range items {
			ids = append(ids, it.ID)
			if it.Account.Login != "" {
				out.Accounts[it.ID] = it.Account.Login
			}
		}
		if len(items) < listPerPage {
			break
		}
	}
	for _, id := range ids {
		repos, err := listInstallationRepos(ctx, httpClient, apiBaseURL, appID, id, key)
		if err != nil {
			out.Failed[id] = true
		}
		out.Installations[id] = repos
	}
	out.Complete = len(out.Failed) == 0
	return out, nil
}

// listInstallationRepos returns what it read; an error means the list is
// partial.
func listInstallationRepos(ctx context.Context, httpClient *http.Client, apiBaseURL string, appID, installationID int64, key *rsa.PrivateKey) ([]string, error) {
	token, _, err := MintInstallationToken(ctx, httpClient, apiBaseURL, appID, installationID, key, nil)
	if err != nil {
		return nil, err
	}
	var repos []string
	for page := 1; page <= maxListPages; page++ {
		var body struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := getJSON(ctx, httpClient, fmt.Sprintf("%s/installation/repositories?per_page=%d&page=%d", apiBaseURL, listPerPage, page), "token "+token, &body); err != nil {
			return repos, err
		}
		for _, r := range body.Repositories {
			repos = append(repos, r.FullName)
		}
		if len(body.Repositories) < listPerPage {
			return repos, nil
		}
	}
	return repos, fmt.Errorf("github-app: installation %d repositories exceed %d pages", installationID, maxListPages)
}

func getJSON(ctx context.Context, httpClient *http.Client, url, auth string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxListResponseBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxListResponseBytes {
		return fmt.Errorf("response exceeds %d bytes", maxListResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateErrorBody(string(body)))
	}
	return json.Unmarshal(body, v)
}
