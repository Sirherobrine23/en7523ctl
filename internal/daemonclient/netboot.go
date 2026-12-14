package daemonclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/bootpd"
)

// NetbootStatus returns the running daemon's BOOTP/DHCP netboot status.
func (c *Client) NetbootStatus(ctx context.Context) (bootpd.Status, error) {
	resp, err := c.request(ctx, http.MethodGet, "/api/netboot", nil)
	if err != nil {
		return bootpd.Status{}, err
	}
	if resp.StatusCode/100 != 2 {
		return bootpd.Status{}, decodeHTTPError(resp)
	}
	defer resp.Body.Close()
	var st bootpd.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return bootpd.Status{}, err
	}
	return st, nil
}

// SetNetbootFile overrides the daemon's active BOOTP/DHCP boot filename with a
// file already present in the daemon's TFTP root or search directories.
func (c *Client) SetNetbootFile(ctx context.Context, filename string) (bootpd.Status, error) {
	payload, err := json.Marshal(struct {
		File string `json:"file"`
	}{File: filename})
	if err != nil {
		return bootpd.Status{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL+"/api/netboot/file", bytes.NewReader(payload))
	if err != nil {
		return bootpd.Status{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return bootpd.Status{}, err
	}
	if resp.StatusCode/100 != 2 {
		return bootpd.Status{}, decodeHTTPError(resp)
	}
	defer resp.Body.Close()
	var st bootpd.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return bootpd.Status{}, err
	}
	return st, nil
}

// UploadNetbootFile uploads a local file to a daemon-owned temporary file and
// sets it as the active BOOTP/DHCP boot filename without modifying tftp.root
// or config.json.
func (c *Client) UploadNetbootFile(ctx context.Context, localPath, remoteName string) (bootpd.Status, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return bootpd.Status{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return bootpd.Status{}, err
	}
	if !info.Mode().IsRegular() {
		return bootpd.Status{}, fmt.Errorf("%s is not a regular file", localPath)
	}
	if remoteName == "" {
		remoteName = filepath.Base(localPath)
	}

	endpoint := fmt.Sprintf("%s/api/netboot/file?name=%s", c.BaseURL, url.QueryEscape(remoteName))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, f)
	if err != nil {
		return bootpd.Status{}, err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return bootpd.Status{}, err
	}
	if resp.StatusCode/100 != 2 {
		return bootpd.Status{}, decodeHTTPError(resp)
	}
	defer resp.Body.Close()
	var st bootpd.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return bootpd.Status{}, err
	}
	return st, nil
}

// ResetNetbootFile clears any runtime override (and deletes its temporary file,
// if any) so the daemon reverts to the boot_file configured in config.json.
func (c *Client) ResetNetbootFile(ctx context.Context) (bootpd.Status, error) {
	resp, err := c.request(ctx, http.MethodDelete, "/api/netboot/file", nil)
	if err != nil {
		return bootpd.Status{}, err
	}
	if resp.StatusCode/100 != 2 {
		return bootpd.Status{}, decodeHTTPError(resp)
	}
	defer resp.Body.Close()
	var st bootpd.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return bootpd.Status{}, err
	}
	return st, nil
}
