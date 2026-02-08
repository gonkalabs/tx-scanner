package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gonkalabs/tx-scanner-go/internal/models"
)

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL string, timeout time.Duration) *Client {
	// Create HTTP client with proper connection pooling and limits
	// This ensures we don't exhaust system resources with too many connections
	transport := &http.Transport{
		MaxIdleConns:        100,              // Maximum idle connections across all hosts
		MaxIdleConnsPerHost: 10,               // Maximum idle connections per host
		MaxConnsPerHost:     50,               // Maximum total connections per host
		IdleConnTimeout:     90 * time.Second, // How long idle connections stay open
		DisableKeepAlives:   false,            // Keep connections alive for reuse
		// Timeouts to prevent hanging
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	return &Client{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}
}

func (c *Client) GetBlockResults(ctx context.Context, height int64) (*models.BlockResult, error) {
	url := fmt.Sprintf("%s/block_results?height=%d", c.baseURL, height)
	
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch block results: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("unexpected status code %d: %s", resp.StatusCode, string(body))
	}

	var blockResult models.BlockResult
	if err := json.NewDecoder(resp.Body).Decode(&blockResult); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &blockResult, nil
}

func (c *Client) GetBlockHeader(ctx context.Context, height int64) (*models.BlockHeader, error) {
	url := fmt.Sprintf("%s/block?height=%d", c.baseURL, height)
	
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch block header: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("unexpected status code %d: %s", resp.StatusCode, string(body))
	}

	// Read the response body for debugging
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	var blockHeader models.BlockHeader
	if err := json.Unmarshal(body, &blockHeader); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &blockHeader, nil
}

func (c *Client) GetLatestBlockHeight(ctx context.Context) (int64, error) {
	url := fmt.Sprintf("%s/status", c.baseURL)
	
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("failed to fetch latest block: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return 0, fmt.Errorf("unexpected status code %d: %s", resp.StatusCode, string(body))
	}

	var statusResp struct {
		Result struct {
			SyncInfo struct {
				LatestBlockHeight string `json:"latest_block_height"`
			} `json:"sync_info"`
		} `json:"result"`
	}
	
	if err := json.NewDecoder(resp.Body).Decode(&statusResp); err != nil {
		return 0, fmt.Errorf("failed to decode response: %w", err)
	}

	var height int64
	fmt.Sscanf(statusResp.Result.SyncInfo.LatestBlockHeight, "%d", &height)
	
	return height, nil
}

// GetTransactionByHash fetches a transaction by its hash from the blockchain
// This is used as a fallback when the transaction is not found in ClickHouse
func (c *Client) GetTransactionByHash(ctx context.Context, txHash string) (*models.BlockResult, *models.BlockHeader, int64, int32, error) {
	// First, we need to search for the transaction across blocks
	// Unfortunately, Tendermint RPC doesn't have a direct tx_by_hash endpoint
	// We'll use tx_search instead
	url := fmt.Sprintf("%s/tx_search?query=\"tx.hash='%s'\"&prove=false", c.baseURL, txHash)
	
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("failed to fetch transaction: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, nil, 0, 0, fmt.Errorf("unexpected status code %d: %s", resp.StatusCode, string(body))
	}

	var searchResp struct {
		Result struct {
			Txs []struct {
				Hash     string `json:"hash"`
				Height   string `json:"height"`
				Index    uint32 `json:"index"`
				TxResult struct {
					Code      int               `json:"code"`
					Data      string            `json:"data"`
					Log       string            `json:"log"`
					Info      string            `json:"info"`
					GasWanted string            `json:"gas_wanted"`
					GasUsed   string            `json:"gas_used"`
					Events    []models.Event    `json:"events"`
					Codespace string            `json:"codespace"`
				} `json:"tx_result"`
			} `json:"txs"`
			TotalCount string `json:"total_count"`
		} `json:"result"`
	}
	
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		return nil, nil, 0, 0, fmt.Errorf("failed to decode response: %w", err)
	}

	if len(searchResp.Result.Txs) == 0 {
		return nil, nil, 0, 0, fmt.Errorf("transaction not found")
	}

	tx := searchResp.Result.Txs[0]
	
	// Parse height
	var height int64
	fmt.Sscanf(tx.Height, "%d", &height)
	
	// Now fetch the full block results and header for this height
	blockResult, err := c.GetBlockResults(ctx, height)
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("failed to fetch block results: %w", err)
	}
	
	blockHeader, err := c.GetBlockHeader(ctx, height)
	if err != nil {
		return nil, nil, 0, 0, fmt.Errorf("failed to fetch block header: %w", err)
	}
	
	return blockResult, blockHeader, height, int32(tx.Index), nil
}
