// Package api implements the low-level HTTP client for Actual Budget's server endpoints.
package api

import "github.com/yashafromrussia/actual-go/internal/crypto"

// StatusResponse is the common wrapper returned by Actual server JSON endpoints.
type StatusResponse struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// LoginResponse is returned by POST /account/login.
type LoginResponse struct {
	StatusResponse
	Data struct {
		Token     string `json:"token"`
		ReturnURL string `json:"returnUrl,omitempty"`
	} `json:"data"`
}

// ValidateResponse is returned by GET /account/validate.
type ValidateResponse struct {
	StatusResponse
	Data struct {
		Validated   bool   `json:"validated"`
		UserName    string `json:"userName,omitempty"`
		Permission  string `json:"permission,omitempty"`
		UserID      string `json:"userId,omitempty"`
		DisplayName string `json:"displayName,omitempty"`
		LoginMethod string `json:"loginMethod,omitempty"`
	} `json:"data"`
}

// InfoResponse is returned by GET /info.
type InfoResponse struct {
	Build struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Version     string `json:"version"`
	} `json:"build"`
}

// RemoteFile represents a budget file listed by GET /sync/list-user-files.
type RemoteFile struct {
	FileID       string `json:"fileId"`
	GroupID      string `json:"groupId"`
	Name         string `json:"name"`
	Deleted      int    `json:"deleted"`
	EncryptKeyID string `json:"encryptKeyId"`
}

// ListUserFilesResponse is returned by GET /sync/list-user-files.
type ListUserFilesResponse struct {
	StatusResponse
	Data []RemoteFile `json:"data"`
}

// RemoteFileInfo represents detailed file metadata from GET /sync/get-user-file-info.
type RemoteFileInfo struct {
	FileID      string              `json:"fileId"`
	GroupID     string              `json:"groupId"`
	Name        string              `json:"name"`
	Deleted     int                 `json:"deleted"`
	EncryptMeta *crypto.EncryptMeta `json:"encryptMeta"`
}

// GetUserFileInfoResponse is returned by GET /sync/get-user-file-info.
type GetUserFileInfoResponse struct {
	StatusResponse
	Data RemoteFileInfo `json:"data"`
}

// UserKeyInfo holds the encryption key metadata returned by POST /sync/user-get-key.
type UserKeyInfo struct {
	ID   string `json:"id"`
	Salt string `json:"salt"`
	Test string `json:"test"`
}

// UserGetKeyResponse is returned by POST /sync/user-get-key.
type UserGetKeyResponse struct {
	StatusResponse
	Data UserKeyInfo `json:"data"`
}

// NeedsBootstrapResponse is returned by GET /account/needs-bootstrap.
type NeedsBootstrapResponse struct {
	StatusResponse
	Data struct {
		Bootstrapped bool `json:"bootstrapped"`
	} `json:"data"`
}

// UploadUserFileResponse is returned by POST /sync/upload-user-file.
type UploadUserFileResponse struct {
	StatusResponse
	GroupID string `json:"groupId"`
}
