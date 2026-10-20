package api

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/rwx-cloud/rwx/internal/errors"
)

func (c Client) identityRequest(method, endpoint string, body, result any) error {
	var encoded bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&encoded).Encode(body); err != nil {
			return errors.Wrap(err, "unable to encode as JSON")
		}
	}
	req, err := http.NewRequest(method, endpoint, &encoded)
	if err != nil {
		return errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.RoundTrip(req)
	if err != nil {
		return errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()
	if err := decodeResponseJSON(resp, result); err != nil {
		return err
	}
	if header := resp.Header.Get("X-RWX-Iac-Warning"); header != "" && c.OnIACWarning != nil {
		var warnings []string
		if json.Unmarshal([]byte(header), &warnings) == nil {
			for _, warning := range warnings {
				c.OnIACWarning(warning)
			}
		}
	}
	return nil
}
