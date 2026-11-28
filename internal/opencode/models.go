package opencode

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Model contains selection metadata only; catalog settings may contain
// provider credentials and must never be forwarded to Discord or logs.
type Model struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
}

func (m Model) String() string { return m.ProviderID + "/" + m.ID }

var ErrModelUnavailable = errors.New("model is not an available tool-capable model")

func (c *Client) modelLocation() string {
	return "?" + url.Values{"location[directory]": {c.directory}}.Encode()
}

// catalog lists enabled, active, tool-capable models. OpenRouter's own routers
// (except openrouter/free) report a zero price but bill the routed model.
func (c *Client) catalog(ctx context.Context) ([]Model, error) {
	var response struct {
		Data []struct {
			Model
			Enabled      bool   `json:"enabled"`
			Status       string `json:"status"`
			Capabilities struct {
				Tools bool `json:"tools"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := c.request(ctx, "GET", "/api/model"+c.modelLocation(), nil, &response); err != nil {
		return nil, err
	}
	var models []Model
	for _, m := range response.Data {
		if !m.Enabled || m.Status != "active" || !m.Capabilities.Tools || m.ID == "" || m.ProviderID == "" {
			continue
		}
		if m.ProviderID == "openrouter" && strings.HasPrefix(m.ID, "openrouter/") && m.ID != "openrouter/free" {
			continue
		}
		models = append(models, m.Model)
	}
	return models, nil
}

// SelectModel sets the bot-wide model from OPENCODE_MODEL by its full
// providerID/modelID; every subsequent Ask switches its session to it first.
// OpenCode fills its catalog shortly after startup, so an empty catalog is
// retried until ctx expires.
func (c *Client) SelectModel(ctx context.Context, fullID string) (Model, error) {
	fullID = strings.TrimSpace(fullID)
	for {
		catalog, err := c.catalog(ctx)
		if err != nil {
			return Model{}, err
		}
		if len(catalog) > 0 {
			for _, m := range catalog {
				if m.String() == fullID {
					c.modelMu.Lock()
					c.selectedModel = m
					c.modelMu.Unlock()
					return m, nil
				}
			}
			return Model{}, ErrModelUnavailable
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Model{}, fmt.Errorf("OpenCode model catalog stayed empty: %w", ctx.Err())
		case <-timer.C:
		}
	}
}
