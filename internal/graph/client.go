package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const baseURL = "https://graph.microsoft.com/v1.0"

// ErrDeltaExpired means the stored delta link is no longer valid; start a fresh sync.
var ErrDeltaExpired = errors.New("delta token expired")

type Client struct {
	auth *Auth
	http *http.Client
}

func NewClient(auth *Auth) *Client {
	return &Client{auth: auth, http: &http.Client{Timeout: 60 * time.Second}}
}

type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("graph: HTTP %d %s: %s", e.Status, e.Code, e.Msg)
}

func (c *Client) get(ctx context.Context, rawURL string, out any) error {
	if !strings.HasPrefix(rawURL, "https://") {
		rawURL = baseURL + rawURL
	}
	for attempt := 0; ; attempt++ {
		tok, err := c.auth.Token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Prefer", `outlook.body-content-type="text"`)
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusOK {
			return json.Unmarshal(body, out)
		}
		// Throttled or transient: back off and retry a few times.
		if (resp.StatusCode == 429 || resp.StatusCode >= 500) && attempt < 4 {
			wait := time.Duration(1<<attempt) * time.Second
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
				wait = time.Duration(s) * time.Second
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if resp.StatusCode == http.StatusGone || e.Error.Code == "SyncStateNotFound" || e.Error.Code == "syncStateNotFound" {
			return ErrDeltaExpired
		}
		return &apiError{Status: resp.StatusCode, Code: e.Error.Code, Msg: e.Error.Message}
	}
}

type folder struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

// ResolveFolder turns a path like "Applications" or "Inbox/Applications" into a folder id.
func (c *Client) ResolveFolder(ctx context.Context, path string) (string, error) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	listURL := "/me/mailFolders?$top=250&$select=id,displayName"
	var id string
	for i, name := range parts {
		found := ""
		next := listURL
		var seen []string
		for next != "" && found == "" {
			var page struct {
				Value    []folder `json:"value"`
				NextLink string   `json:"@odata.nextLink"`
			}
			if err := c.get(ctx, next, &page); err != nil {
				return "", fmt.Errorf("list folders: %w", err)
			}
			for _, f := range page.Value {
				seen = append(seen, f.DisplayName)
				if strings.EqualFold(f.DisplayName, name) {
					found = f.ID
					break
				}
			}
			next = page.NextLink
		}
		if found == "" {
			where := "top level"
			if i > 0 {
				where = strings.Join(parts[:i], "/")
			}
			return "", fmt.Errorf("mail folder %q not found under %s (found: %s)", name, where, strings.Join(seen, ", "))
		}
		id = found
		listURL = "/me/mailFolders/" + url.PathEscape(id) + "/childFolders?$top=250&$select=id,displayName"
	}
	return id, nil
}

// Delta returns ids of messages added or changed since deltaLink (or all messages in
// the folder when deltaLink is empty), and the new delta link to store.
func (c *Client) Delta(ctx context.Context, folderID, deltaLink string) (ids []string, newDeltaLink string, err error) {
	next := deltaLink
	if next == "" {
		next = "/me/mailFolders/" + url.PathEscape(folderID) + "/messages/delta?$select=id,receivedDateTime"
	}
	for next != "" {
		var page struct {
			Value []struct {
				ID      string          `json:"id"`
				Removed json.RawMessage `json:"@removed"`
			} `json:"value"`
			NextLink  string `json:"@odata.nextLink"`
			DeltaLink string `json:"@odata.deltaLink"`
		}
		if err := c.get(ctx, next, &page); err != nil {
			return nil, "", err
		}
		for _, m := range page.Value {
			if m.Removed == nil {
				ids = append(ids, m.ID)
			}
		}
		next = page.NextLink
		if page.DeltaLink != "" {
			newDeltaLink = page.DeltaLink
		}
	}
	return ids, newDeltaLink, nil
}

type Message struct {
	ID                string    `json:"id"`
	InternetMessageID string    `json:"internetMessageId"`
	Subject           string    `json:"subject"`
	BodyPreview       string    `json:"bodyPreview"`
	ReceivedDateTime  time.Time `json:"receivedDateTime"`
	From              struct {
		EmailAddress struct {
			Name    string `json:"name"`
			Address string `json:"address"`
		} `json:"emailAddress"`
	} `json:"from"`
	Body struct {
		ContentType string `json:"contentType"`
		Content     string `json:"content"`
	} `json:"body"`
}

func (c *Client) GetMessage(ctx context.Context, id string) (*Message, error) {
	var m Message
	err := c.get(ctx, "/me/messages/"+url.PathEscape(id)+
		"?$select=id,internetMessageId,subject,bodyPreview,receivedDateTime,from,body", &m)
	if err != nil {
		return nil, err
	}
	return &m, nil
}
