package parser

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gonkalabs/tx-scanner-go/internal/models"
)

type Parser struct {
	transferRules *TransferDetectionRules
}

func NewParser() *Parser {
	return &Parser{
		transferRules: NewTransferDetectionRules(),
	}
}

// ParseBlockTransactions extracts all transactions from block results
func (p *Parser) ParseBlockTransactions(blockResult *models.BlockResult, blockTime time.Time) ([]models.Transaction, error) {
	var transactions []models.Transaction

	height, err := strconv.ParseInt(blockResult.Result.Height, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("failed to parse block height: %w", err)
	}

	// Parse each transaction result
	for txIndex, txResult := range blockResult.Result.TxsResults {
		tx := p.parseTxResult(txResult, height, blockTime, txIndex)
		transactions = append(transactions, tx)
	}

	return transactions, nil
}

func (p *Parser) parseTxResult(txResult models.TxResult, blockHeight int64, blockTime time.Time, txIndex int) models.Transaction {
	// Determine transaction type from events using enhanced rules
	txType := p.determineTxType(txResult.Events)
	
	// Extract sender, recipient, and amount using sophisticated rules
	// Different transaction types have different extraction priorities
	sender, recipient, amount := p.extractAddressesAndAmount(txType, txResult.Events)
	
	// For failed transactions or when no sender found, use fee_payer as fallback
	if sender == "" {
		sender = p.extractFeePayer(txResult.Events)
	}
	
	// Extract fee information
	fee := p.extractFee(txResult.Events)
	
	// Parse gas values
	gasUsed, _ := strconv.ParseInt(txResult.GasUsed, 10, 64)
	gasWanted, _ := strconv.ParseInt(txResult.GasWanted, 10, 64)
	
	// Serialize events to JSON
	eventsJSON, _ := json.Marshal(txResult.Events)
	
	// Generate transaction hash from events (since we don't have the raw tx)
	txHash := p.generateTxHash(blockHeight, txIndex, txResult.Events)
	
	// Truncate blockTime to seconds for ClickHouse DateTime64 storage
	// ClickHouse DateTime64 valid range: 1900-01-01 to 2262-04-11
	blockTime = blockTime.Truncate(time.Second)
	
	// Validate timestamp is within ClickHouse DateTime64 range
	// Blockchain timestamps should always be valid (between Unix epoch and far future)
	minTime := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	maxTime := time.Date(2262, 4, 11, 23, 47, 16, 0, time.UTC)
	
	// Log warning if timestamp is outside expected range, but DO NOT replace it
	// The blockchain timestamp is authoritative - we should never use time.Now()
	if blockTime.Before(minTime) {
		// This should never happen with valid blockchain data
		// Log error but keep the original timestamp
		fmt.Printf("WARNING: Block %d has timestamp before Unix epoch: %v\n", blockHeight, blockTime)
	} else if blockTime.After(maxTime) {
		// This should never happen unless we're in year 2262+
		fmt.Printf("WARNING: Block %d has timestamp after ClickHouse max: %v\n", blockHeight, blockTime)
	}
	
	return models.Transaction{
		TxHash:      txHash,
		BlockHeight: blockHeight,
		BlockTime:   blockTime,
		TxIndex:     int32(txIndex),
		TxType:      txType,
		Success:     txResult.Code == 0,
		GasUsed:     gasUsed,
		GasWanted:   gasWanted,
		Events:      string(eventsJSON),
		Sender:      sender,
		Recipient:   recipient,
		Amount:      amount,
		Memo:        "",
		Fee:         fee,
		CreatedAt:   time.Now().Truncate(time.Second),
	}
}

func (p *Parser) determineTxType(events []models.Event) string {
	// PRIORITY 0: Detect inference-related transactions explicitly
	if inferenceType := p.getInferenceType(events); inferenceType != "" {
		return inferenceType
	}

	// PRIORITY 1: Check if it's a transfer using clear rules
	if p.transferRules.IsTransfer(events) {
		return p.transferRules.GetTransferType(events)
	}

	// PRIORITY 2: Check for message action attribute (most specific)
	for _, event := range events {
		if event.Type == "message" {
			for _, attr := range event.Attributes {
				if attr.Key == "action" && attr.Value != "" {
					return attr.Value
				}
			}
		}
	}

	// PRIORITY 3: Check for specific event types
	typeMap := map[string]int{
		"delegate":           1,
		"unbond":             2,
		"redelegate":         3,
		"withdraw_rewards":   4,
		"create_validator":   5,
		"edit_validator":     6,
		"unjail":             7,
		"submit_proposal":    8,
		"vote":               9,
		"deposit":            10,
		"message":            11,
		"coin_spent":         12,
		"coin_received":      13,
	}

	bestType := "unknown"
	bestPriority := 999

	for _, event := range events {
		if priority, exists := typeMap[event.Type]; exists && priority < bestPriority {
			bestType = event.Type
			bestPriority = priority
		}
	}

	return bestType
}

func (p *Parser) getInferenceType(events []models.Event) string {
	for _, event := range events {
		if strings.Contains(strings.ToLower(event.Type), "inference") {
			return event.Type
		}

		for _, attr := range event.Attributes {
			key := strings.ToLower(attr.Key)
			value := strings.ToLower(attr.Value)

			if key == "action" && strings.Contains(value, "inference") {
				return attr.Value
			}
			if key == "module" && strings.Contains(value, "inference") {
				if attr.Value != "" {
					return attr.Value
				}
				return "inference"
			}
		}
	}

	return ""
}

// extractAddressesAndAmount uses sophisticated rules based on transaction type
// to avoid confusing fee payer with actual sender
func (p *Parser) extractAddressesAndAmount(txType string, events []models.Event) (sender, recipient, amount string) {
	// Priority-based extraction based on transaction type
	
	// For TRANSFERS: Use transfer/coin_spent/coin_received events (NOT message sender - that's fee payer)
	if strings.Contains(txType, "transfer") || strings.Contains(txType, "MsgSend") {
		sender, recipient, amount = p.extractFromTransferEvents(events)
		return
	}
	
	// For REWARD CLAIMS: Use withdraw_rewards event
	if strings.Contains(txType, "withdraw") || strings.Contains(txType, "claim") || 
	   strings.Contains(txType, "MsgWithdrawDelegatorReward") {
		sender, recipient, amount = p.extractFromRewardEvents(events)
		return
	}
	
	// For STAKING: Use delegate/unbond/redelegate events
	if strings.Contains(txType, "delegate") || strings.Contains(txType, "unbond") || 
	   strings.Contains(txType, "redelegate") {
		sender, recipient, amount = p.extractFromStakingEvents(events)
		return
	}
	
	// For AUTHZ (MsgExec): Look for the ACTUAL action inside, not the executor
	if strings.Contains(txType, "MsgExec") || strings.Contains(txType, "authz") {
		// For authz, the message.sender is the grantee (executor), not the granter
		// Try to find the actual transfer/action inside
		if s, r, a := p.extractFromTransferEvents(events); s != "" || r != "" {
			return s, r, a
		}
		// Fallback: use message sender (grantee)
		sender = p.extractMessageSender(events)
		return
	}
	
	// For GOVERNANCE: Use vote/deposit events
	if strings.Contains(txType, "vote") || strings.Contains(txType, "proposal") || 
	   strings.Contains(txType, "deposit") {
		sender = p.extractMessageSender(events)
		// For governance, recipient is not applicable
		return
	}
	
	// For OTHER TYPES: Try generic extraction, but prefer specific events over message.sender
	// Try transfer events first
	if s, r, a := p.extractFromTransferEvents(events); s != "" || r != "" {
		return s, r, a
	}
	
	// Last resort: use message sender (but this might be fee payer!)
	sender = p.extractMessageSender(events)
	return
}

// extractFromTransferEvents extracts from transfer/coin_spent/coin_received events
func (p *Parser) extractFromTransferEvents(events []models.Event) (sender, recipient, amount string) {
	// Try transfer events first (with msg_index to avoid fee transfers)
	for _, event := range events {
		if event.Type == "transfer" {
			hasMsgIndex := false
			var s, r, a string
			
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "msg_index":
					hasMsgIndex = true
				case "sender":
					s = attr.Value
				case "recipient":
					r = attr.Value
				case "amount":
					a = attr.Value
				}
			}
			
			// Prioritize transfers with msg_index (actual message transfers, not fees)
			if hasMsgIndex && s != "" {
				sender = s
				recipient = r
				amount = a
				return
			}
			
			// Collect any transfer as fallback
			if s != "" && sender == "" {
				sender = s
				recipient = r
				amount = a
			}
		}
	}
	
	// If no transfer event, try coin_spent/coin_received
	if sender == "" {
		for _, event := range events {
			if event.Type == "coin_spent" {
				for _, attr := range event.Attributes {
					if attr.Key == "spender" {
						sender = attr.Value
					}
					if attr.Key == "amount" && amount == "" {
						amount = attr.Value
					}
				}
			}
			if event.Type == "coin_received" {
				for _, attr := range event.Attributes {
					if attr.Key == "receiver" {
						recipient = attr.Value
					}
				}
			}
		}
	}
	
	return
}

// extractFromRewardEvents extracts from withdraw_rewards event
func (p *Parser) extractFromRewardEvents(events []models.Event) (sender, recipient, amount string) {
	for _, event := range events {
		if event.Type == "withdraw_rewards" {
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "delegator":
					sender = attr.Value  // delegator is the claimer
				case "validator":
					recipient = attr.Value  // validator paid the rewards
				case "amount":
					amount = attr.Value
				}
			}
			if sender != "" {
				return
			}
		}
	}
	return
}

// extractFromStakingEvents extracts from delegate/unbond/redelegate events
func (p *Parser) extractFromStakingEvents(events []models.Event) (sender, recipient, amount string) {
	for _, event := range events {
		switch event.Type {
		case "delegate":
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "delegator":
					sender = attr.Value
				case "validator":
					recipient = attr.Value
				case "amount":
					amount = attr.Value
				}
			}
		case "unbond":
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "delegator":
					sender = attr.Value
				case "validator":
					recipient = attr.Value
				case "amount":
					amount = attr.Value
				}
			}
		case "redelegate":
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "delegator":
					sender = attr.Value
				case "source_validator":
					// For redelegate, we could show source or destination
					// Let's use destination as recipient
					if recipient == "" {
						recipient = attr.Value
					}
				case "destination_validator":
					recipient = attr.Value
				case "amount":
					amount = attr.Value
				}
			}
		}
		
		if sender != "" {
			return
		}
	}
	return
}

// extractMessageSender extracts sender from message event (use as last resort!)
func (p *Parser) extractMessageSender(events []models.Event) string {
	for _, event := range events {
		if event.Type == "message" {
			for _, attr := range event.Attributes {
				if attr.Key == "sender" {
					return attr.Value
				}
			}
		}
	}
	return ""
}

func (p *Parser) extractFee(events []models.Event) string {
	for _, event := range events {
		if event.Type == "tx" {
			for _, attr := range event.Attributes {
				if attr.Key == "fee" {
					return attr.Value
				}
			}
		}
	}
	return ""
}

// extractFeePayer extracts fee_payer from tx event (fallback for failed txs)
func (p *Parser) extractFeePayer(events []models.Event) string {
	for _, event := range events {
		if event.Type == "tx" {
			for _, attr := range event.Attributes {
				if attr.Key == "fee_payer" {
					return attr.Value
				}
			}
		}
	}
	return ""
}

func (p *Parser) generateTxHash(blockHeight int64, txIndex int, events []models.Event) string {
	// Generate a deterministic hash from block height, tx index, and events
	data := fmt.Sprintf("%d-%d-%v", blockHeight, txIndex, events)
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// ExtractTxHashFromRawTx extracts the actual transaction hash from raw transaction bytes
func (p *Parser) ExtractTxHashFromRawTx(rawTx string) string {
	// Decode base64 transaction
	txBytes, err := base64.StdEncoding.DecodeString(rawTx)
	if err != nil {
		return ""
	}
	
	// Calculate SHA256 hash
	hash := sha256.Sum256(txBytes)
	return hex.EncodeToString(hash[:])
}
