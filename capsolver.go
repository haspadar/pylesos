package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

const capsolverTurnstileType = "AntiTurnstileTaskProxyLess"

// capsolver решает Turnstile через сервис capsolver.com.
type capsolver struct {
	baseURL   string
	apiKey    string
	pollEvery time.Duration
}

func newCapsolver(apiKey string) *capsolver {
	return &capsolver{baseURL: "https://api.capsolver.com", apiKey: apiKey, pollEvery: 2 * time.Second}
}

func (c *capsolver) SolveTurnstile(ctx context.Context, pageURL, siteKey string) (string, error) {
	taskID, err := c.createTask(ctx, pageURL, siteKey)
	if err != nil {
		return "", err
	}
	for {
		token, ready, err := c.taskResult(ctx, taskID)
		if err != nil {
			return "", err
		}
		if ready {
			return token, nil
		}
		if err := waitUntil(ctx, time.Now().Add(c.pollEvery)); err != nil {
			return "", err
		}
	}
}

func (c *capsolver) createTask(ctx context.Context, pageURL, siteKey string) (string, error) {
	var response capsolverCreateResponse
	err := c.post(ctx, "/createTask", capsolverCreateRequest{
		ClientKey: c.apiKey,
		Task:      capsolverTask{Type: capsolverTurnstileType, WebsiteURL: pageURL, WebsiteKey: siteKey},
	}, &response)
	if err != nil {
		return "", err
	}
	if response.ErrorID != 0 {
		return "", fmt.Errorf("capsolver createTask: %s", response.ErrorDescription)
	}
	return response.TaskID, nil
}

func (c *capsolver) taskResult(ctx context.Context, taskID string) (string, bool, error) {
	var response capsolverResultResponse
	err := c.post(ctx, "/getTaskResult", capsolverResultRequest{ClientKey: c.apiKey, TaskID: taskID}, &response)
	if err != nil {
		return "", false, err
	}
	if response.ErrorID != 0 {
		return "", false, fmt.Errorf("capsolver getTaskResult: %s", response.ErrorDescription)
	}
	if response.Status != "ready" {
		return "", false, nil
	}
	return response.Solution.Token, true, nil
}

func (c *capsolver) post(ctx context.Context, path string, payload, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("capsolver answered %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type capsolverTask struct {
	Type       string `json:"type"`
	WebsiteURL string `json:"websiteURL"`
	WebsiteKey string `json:"websiteKey"`
}

type capsolverCreateRequest struct {
	ClientKey string        `json:"clientKey"`
	Task      capsolverTask `json:"task"`
}

type capsolverCreateResponse struct {
	ErrorID          int    `json:"errorId"`
	TaskID           string `json:"taskId"`
	ErrorDescription string `json:"errorDescription"`
}

type capsolverResultRequest struct {
	ClientKey string `json:"clientKey"`
	TaskID    string `json:"taskId"`
}

type capsolverResultResponse struct {
	ErrorID          int    `json:"errorId"`
	Status           string `json:"status"`
	ErrorDescription string `json:"errorDescription"`
	Solution         struct {
		Token string `json:"token"`
	} `json:"solution"`
}
