package models

import (
	"strings"
	"time"
)

// Transaction represents a blockchain transaction
type Transaction struct {
	TxHash      string    `json:"tx_hash"`
	BlockHeight int64     `json:"block_height"`
	BlockTime   time.Time `json:"block_time"`
	TxIndex     int32     `json:"tx_index"`
	TxType      string    `json:"tx_type"`
	Success     bool      `json:"success"`
	GasUsed     int64     `json:"gas_used"`
	GasWanted   int64     `json:"gas_wanted"`
	
	// Event data (stored as JSON strings in ClickHouse)
	Events      string    `json:"events"`
	
	// Parsed fields for common transaction types
	Sender      string    `json:"sender,omitempty"`
	Recipient   string    `json:"recipient,omitempty"`
	Amount      string    `json:"amount,omitempty"`
	
	// Additional metadata
	Memo        string    `json:"memo,omitempty"`
	Fee         string    `json:"fee,omitempty"`
	
	CreatedAt   time.Time `json:"created_at"`
}

// Event represents a transaction event
type Event struct {
	Type       string      `json:"type"`
	Attributes []Attribute `json:"attributes"`
}

// Attribute represents an event attribute
type Attribute struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Index bool   `json:"index,omitempty"`
}

// BlockResult represents the RPC block_results response
type BlockResult struct {
	Result struct {
		Height          string `json:"height"`
		TxsResults      []TxResult `json:"txs_results"`
		FinalizeBlockEvents []Event `json:"finalize_block_events"`
	} `json:"result"`
}

// TxResult represents a single transaction result
type TxResult struct {
	Code      int     `json:"code"`
	Data      string  `json:"data"`
	Log       string  `json:"log"`
	Info      string  `json:"info"`
	GasWanted string  `json:"gas_wanted"`
	GasUsed   string  `json:"gas_used"`
	Events    []Event `json:"events"`
	Codespace string  `json:"codespace"`
}

// RPCTime is a custom time type that can handle nanosecond precision timestamps from RPC
type RPCTime struct {
	time.Time
}

// UnmarshalJSON implements custom JSON unmarshaling for RPC timestamps with nanosecond precision
func (rt *RPCTime) UnmarshalJSON(data []byte) error {
	// Remove quotes
	s := strings.Trim(string(data), `"`)
	
	if s == "null" || s == "" {
		rt.Time = time.Time{}
		return nil
	}
	
	// Handle RFC3339Nano format with potential extra precision
	// Go's time.Parse doesn't handle more than 9 digits of fractional seconds
	// But Tendermint can send timestamps like "2026-01-12T19:19:53.905319857Z"
	
	// Try standard RFC3339Nano first
	t, err := time.Parse(time.RFC3339Nano, s)
	if err == nil {
		rt.Time = t
		return nil
	}
	
	// If that fails, try RFC3339 without nanoseconds
	t, err = time.Parse(time.RFC3339, s)
	if err == nil {
		rt.Time = t
		return nil
	}
	
	// If still failing, manually truncate nanoseconds to 9 digits
	if strings.Contains(s, ".") && (strings.HasSuffix(s, "Z") || strings.Contains(s, "+") || strings.Contains(s, "-")) {
		// Find the decimal point and timezone
		parts := strings.Split(s, ".")
		if len(parts) == 2 {
			// Extract fractional seconds and timezone
			fracAndTz := parts[1]
			
			// Find where timezone starts (Z, +, or -)
			tzIdx := len(fracAndTz)
			for i, c := range fracAndTz {
				if c == 'Z' || c == '+' || c == '-' {
					tzIdx = i
					break
				}
			}
			
			frac := fracAndTz[:tzIdx]
			tz := fracAndTz[tzIdx:]
			
			// Truncate to 9 digits (nanoseconds)
			if len(frac) > 9 {
				frac = frac[:9]
			}
			
			// Reconstruct timestamp
			s = parts[0] + "." + frac + tz
			
			t, err = time.Parse(time.RFC3339Nano, s)
			if err == nil {
				rt.Time = t
				return nil
			}
		}
	}
	
	return err
}

// Block represents block header data
type BlockHeader struct {
	Result struct {
		Block struct {
			Header struct {
				Height string  `json:"height"`
				Time   RPCTime `json:"time"`
			} `json:"header"`
			Data struct {
				Txs []string `json:"txs"`
			} `json:"data"`
		} `json:"block"`
	} `json:"result"`
}
