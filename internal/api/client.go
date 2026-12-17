package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/yashafromrussia/actual-go/internal/crdt"
	"github.com/yashafromrussia/actual-go/internal/crypto"
)

const defaultTimeout = 60 * time.Second

// HTTPError represents a non-2xx HTTP response from the Actual server.
type HTTPError struct {
	StatusCode int
	Endpoint   string
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("actual server %s returned HTTP %d: %s", e.Endpoint, e.StatusCode, e.Body)
}

// ErrUnauthorized is returned when authentication with the Actual server fails.
var ErrUnauthorized = errors.New("actual server authorization failed")

// Client is a low-level HTTP client for an Actual Budget server.
type Client struct {
	baseURL      string
	httpClient   *http.Client
	token        string
	extraHeaders map[string]string
}

// NewClient creates a new low-level Actual server HTTP client.
func NewClient(baseURL string, httpClient *http.Client, extraHeaders map[string]string) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}
	headersCopy := make(map[string]string, len(extraHeaders))
	for k, v := range extraHeaders {
		headersCopy[k] = v
	}
	return &Client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		httpClient:   httpClient,
		extraHeaders: headersCopy,
	}
}

// SetToken sets the X-ACTUAL-TOKEN used for authenticated requests.
func (c *Client) SetToken(token string) {
	c.token = token
}

// Token returns the current authentication token.
func (c *Client) Token() string {
	return c.token
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader, headers map[string]string) (*http.Request, error) {
	url := c.baseURL + "/" + strings.TrimLeft(path, "/")
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	for k, v := range c.extraHeaders {
		req.Header.Set(k, v)
	}
	if c.token != "" {
		req.Header.Set("X-ACTUAL-TOKEN", c.token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (c *Client) doRaw(ctx context.Context, method, path string, body io.Reader, headers map[string]string) ([]byte, int, error) {
	req, err := c.newRequest(ctx, method, path, body, headers)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read response body for %s: %w", path, err)
	}
	return data, resp.StatusCode, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, headers map[string]string, out any) error {
	var bodyReader io.Reader
	reqHeaders := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		reqHeaders[k] = v
	}
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal request for %s: %w", path, err)
		}
		bodyReader = bytes.NewReader(raw)
		reqHeaders["Content-Type"] = "application/json"
	}

	data, status, err := c.doRaw(ctx, method, path, bodyReader, reqHeaders)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fmt.Errorf("%w: %s", ErrUnauthorized, strings.TrimSpace(string(data)))
	}
	if status < 200 || status >= 300 {
		return &HTTPError{StatusCode: status, Endpoint: path, Body: strings.TrimSpace(string(data))}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode response for %s: %w", path, err)
		}
	}
	return nil
}

// Login authenticates with the Actual server using password (falling back to
// HTTP header auth if required by the server) and stores the resulting token.
func (c *Client) Login(ctx context.Context, password string) (string, error) {
	return c.loginWithMethod(ctx, password, "password")
}

func (c *Client) loginWithMethod(ctx context.Context, password, method string) (string, error) {
	payload := map[string]string{"loginMethod": method}
	headers := map[string]string{"Content-Type": "application/json"}
	if method == "password" {
		payload["password"] = password
	} else {
		headers["X-ACTUAL-PASSWORD"] = password
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	data, status, err := c.doRaw(ctx, http.MethodPost, "account/login", bytes.NewReader(raw), headers)
	if err != nil {
		return "", err
	}
	bodyStr := string(data)
	if status == http.StatusBadRequest && strings.Contains(bodyStr, "invalid-password") {
		return "", fmt.Errorf("%w: invalid password", ErrUnauthorized)
	}
	if status == http.StatusOK && method == "password" && strings.Contains(bodyStr, "invalid-header") {
		return c.loginWithMethod(ctx, password, "header")
	}
	if status >= 400 {
		return "", &HTTPError{StatusCode: status, Endpoint: "account/login", Body: strings.TrimSpace(bodyStr)}
	}

	var resp LoginResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", fmt.Errorf("decode login response: %w", err)
	}
	if resp.Status == "error" {
		return "", fmt.Errorf("%w: %s", ErrUnauthorized, resp.Reason)
	}
	if resp.Data.Token == "" {
		return "", fmt.Errorf("%w: empty token returned", ErrUnauthorized)
	}
	c.token = resp.Data.Token
	return c.token, nil
}

// Validate checks whether the current token is valid on the server.
func (c *Client) Validate(ctx context.Context) (*ValidateResponse, error) {
	var resp ValidateResponse
	if err := c.doJSON(ctx, http.MethodGet, "account/validate", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Info retrieves server build and version metadata.
func (c *Client) Info(ctx context.Context) (*InfoResponse, error) {
	var resp InfoResponse
	if err := c.doJSON(ctx, http.MethodGet, "info", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListUserFiles lists all budget files available on the Actual server.
func (c *Client) ListUserFiles(ctx context.Context) ([]RemoteFile, error) {
	var resp ListUserFilesResponse
	if err := c.doJSON(ctx, http.MethodGet, "sync/list-user-files", nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// GetUserFileInfo fetches metadata (including encryption IV and authTag) for a file.
func (c *Client) GetUserFileInfo(ctx context.Context, fileID string) (*RemoteFileInfo, error) {
	var resp GetUserFileInfoResponse
	headers := map[string]string{"X-ACTUAL-FILE-ID": fileID}
	if err := c.doJSON(ctx, http.MethodGet, "sync/get-user-file-info", nil, headers, &resp); err != nil {
		return nil, err
	}
	return &resp.Data, nil
}

// UserGetKey retrieves the encryption key salt and test payload for an encrypted file.
func (c *Client) UserGetKey(ctx context.Context, fileID string) (*UserKeyInfo, error) {
	var resp UserGetKeyResponse
	payload := map[string]string{
		"fileId": fileID,
		"token":  c.token,
	}
	headers := map[string]string{"X-ACTUAL-FILE-ID": fileID}
	if err := c.doJSON(ctx, http.MethodPost, "sync/user-get-key", payload, headers, &resp); err != nil {
		return nil, err
	}
	return &resp.Data, nil
}

// DownloadUserFile downloads the raw (possibly encrypted) budget zip archive.
func (c *Client) DownloadUserFile(ctx context.Context, fileID string) ([]byte, error) {
	headers := map[string]string{"X-ACTUAL-FILE-ID": fileID}
	data, status, err := c.doRaw(ctx, http.MethodGet, "sync/download-user-file", nil, headers)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, &HTTPError{StatusCode: status, Endpoint: "sync/download-user-file", Body: strings.TrimSpace(string(data))}
	}
	return data, nil
}

// DataFileIndex fetches the list of schema migration files from the server.
func (c *Client) DataFileIndex(ctx context.Context) ([]string, error) {
	data, status, err := c.doRaw(ctx, http.MethodGet, "data-file-index.txt", nil, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, &HTTPError{StatusCode: status, Endpoint: "data-file-index.txt", Body: strings.TrimSpace(string(data))}
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// DataFile fetches an individual migration file from /data/<path>.
func (c *Client) DataFile(ctx context.Context, filePath string) ([]byte, error) {
	path := "data/" + strings.TrimLeft(filePath, "/")
	data, status, err := c.doRaw(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, &HTTPError{StatusCode: status, Endpoint: path, Body: strings.TrimSpace(string(data))}
	}
	return data, nil
}

// Sync sends a protobuf SyncRequest to POST /sync/sync and decodes the SyncResponse.
func (c *Client) Sync(ctx context.Context, req *crdt.SyncRequest) (*crdt.SyncResponse, error) {
	headers := map[string]string{
		"Content-Type":     "application/actual-sync",
		"X-ACTUAL-FILE-ID": req.FileID,
	}
	data, status, err := c.doRaw(ctx, http.MethodPost, "sync/sync", bytes.NewReader(req.Marshal()), headers)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, &HTTPError{StatusCode: status, Endpoint: "sync/sync", Body: strings.TrimSpace(string(data))}
	}
	return crdt.UnmarshalSyncResponse(data)
}

// NeedsBootstrap checks whether the Actual server still requires initial password setup.
func (c *Client) NeedsBootstrap(ctx context.Context) (bool, error) {
	var resp NeedsBootstrapResponse
	if err := c.doJSON(ctx, http.MethodGet, "account/needs-bootstrap", nil, nil, &resp); err != nil {
		return false, err
	}
	return !resp.Data.Bootstrapped, nil
}

// Bootstrap initializes a fresh Actual server with a password and stores the returned token.
func (c *Client) Bootstrap(ctx context.Context, password string) (string, error) {
	var resp LoginResponse
	if err := c.doJSON(ctx, http.MethodPost, "account/bootstrap", map[string]string{"password": password}, nil, &resp); err != nil {
		return "", err
	}
	if resp.Data.Token == "" {
		return "", fmt.Errorf("%w: empty token returned on bootstrap", ErrUnauthorized)
	}
	c.token = resp.Data.Token
	return c.token, nil
}

// UploadUserFile uploads a budget zip (plaintext or AES-GCM encrypted) to the Actual server.
func (c *Client) UploadUserFile(ctx context.Context, fileID, fileName string, data []byte, encMeta *crypto.EncryptMeta) (string, error) {
	headers := map[string]string{
		"X-ACTUAL-FORMAT":  "2",
		"X-ACTUAL-FILE-ID": fileID,
		"X-ACTUAL-NAME":    fileName,
		"Content-Type":     "application/encrypted-file",
	}
	if encMeta != nil {
		metaJSON, err := json.Marshal(encMeta)
		if err != nil {
			return "", fmt.Errorf("marshal encrypt meta: %w", err)
		}
		headers["X-ACTUAL-ENCRYPT-META"] = string(metaJSON)
	}
	raw, status, err := c.doRaw(ctx, http.MethodPost, "sync/upload-user-file", bytes.NewReader(data), headers)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", &HTTPError{StatusCode: status, Endpoint: "sync/upload-user-file", Body: strings.TrimSpace(string(raw))}
	}
	var resp UploadUserFileResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("decode upload response: %w", err)
	}
	return resp.GroupID, nil
}

// UserCreateKey registers a new E2EE key salt and test payload for a file.
func (c *Client) UserCreateKey(ctx context.Context, fileID, keyID, keySalt string, testPayload *crypto.EncryptedPayload) error {
	testJSON, err := json.Marshal(testPayload)
	if err != nil {
		return fmt.Errorf("marshal test payload: %w", err)
	}
	payload := map[string]string{
		"fileId":      fileID,
		"keyId":       keyID,
		"keySalt":     keySalt,
		"testContent": string(testJSON),
		"token":       c.token,
	}
	var resp StatusResponse
	return c.doJSON(ctx, http.MethodPost, "sync/user-create-key", payload, nil, &resp)
}

// ResetUserFile resets a file's sync state on the server before re-uploading (e.g. when enabling E2EE).
func (c *Client) ResetUserFile(ctx context.Context, fileID string) error {
	payload := map[string]string{
		"fileId": fileID,
		"token":  c.token,
	}
	var resp StatusResponse
	return c.doJSON(ctx, http.MethodPost, "sync/reset-user-file", payload, nil, &resp)
}
