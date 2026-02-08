package parser

import (
	"strings"

	"github.com/gonkalabs/tx-scanner-go/internal/models"
)

// TransferDetectionRules defines clear rules for identifying transfer transactions
type TransferDetectionRules struct{}

// CLEAR RULES FOR TRANSFER DETECTION:
//
// A transaction is considered a TRANSFER if ANY of these conditions are met:
//
// 1. Has event type "transfer" with sender/recipient/amount attributes
// 2. Has event type "coin_spent" AND "coin_received" (indicates token movement)
// 3. Has message action "/cosmos.bank.v1beta1.MsgSend"
// 4. Has message action "/cosmos.bank.v1beta1.MsgMultiSend"
// 5. Has event from module "bank" (module attribute = "bank")
// 6. Is wrapped in MsgExec ("/cosmos.authz.v1beta1.MsgExec") AND contains bank messages
//
// Priority order (if multiple types detected):
// 1. MsgExec with bank operations -> "transfer_exec"
// 2. Direct bank.MsgSend -> "transfer"
// 3. MsgMultiSend -> "multi_transfer"
// 4. Generic transfer event -> "transfer"

func NewTransferDetectionRules() *TransferDetectionRules {
	return &TransferDetectionRules{}
}

// IsTransfer determines if a transaction is a transfer based on events
func (r *TransferDetectionRules) IsTransfer(events []models.Event) bool {
	// Rule 1: Check for transfer event type
	if r.hasTransferEvent(events) {
		return true
	}

	// Rule 2: Check for coin movement (coin_spent + coin_received)
	if r.hasCoinMovement(events) {
		return true
	}

	// Rule 3-4: Check for bank module messages
	if r.hasBankMessage(events) {
		return true
	}

	// Rule 5: Check for bank module attribute
	if r.hasModuleBank(events) {
		return true
	}

	// Rule 6: Check for MsgExec with bank operations
	if r.hasMsgExecWithBank(events) {
		return true
	}

	return false
}

// GetTransferType returns the specific type of transfer
func (r *TransferDetectionRules) GetTransferType(events []models.Event) string {
	// Check for MsgExec with bank operations first (highest priority)
	if r.hasMsgExecWithBank(events) {
		return "transfer_exec"
	}

	// Check for MsgMultiSend
	if r.hasMessageAction(events, "/cosmos.bank.v1beta1.MsgMultiSend") {
		return "multi_transfer"
	}

	// Check for direct MsgSend
	if r.hasMessageAction(events, "/cosmos.bank.v1beta1.MsgSend") {
		return "transfer"
	}

	// Generic transfer
	if r.hasTransferEvent(events) {
		return "transfer"
	}

	// Coin movement detected
	if r.hasCoinMovement(events) {
		return "transfer"
	}

	return "transfer"
}

// Rule 1: Has transfer event
func (r *TransferDetectionRules) hasTransferEvent(events []models.Event) bool {
	for _, event := range events {
		if event.Type == "transfer" {
			// Verify it has the required attributes
			hasSender := false
			hasRecipient := false
			hasAmount := false

			for _, attr := range event.Attributes {
				switch attr.Key {
				case "sender":
					hasSender = true
				case "recipient":
					hasRecipient = true
				case "amount":
					hasAmount = true
				}
			}

			// Valid transfer must have at least sender or recipient with amount
			if (hasSender || hasRecipient) && hasAmount {
				return true
			}
		}
	}
	return false
}

// Rule 2: Has coin movement (coin_spent + coin_received)
func (r *TransferDetectionRules) hasCoinMovement(events []models.Event) bool {
	hasCoinSpent := false
	hasCoinReceived := false

	for _, event := range events {
		if event.Type == "coin_spent" {
			hasCoinSpent = true
		}
		if event.Type == "coin_received" {
			hasCoinReceived = true
		}
	}

	return hasCoinSpent && hasCoinReceived
}

// Rule 3-4: Has bank module message
func (r *TransferDetectionRules) hasBankMessage(events []models.Event) bool {
	bankMessages := []string{
		"/cosmos.bank.v1beta1.MsgSend",
		"/cosmos.bank.v1beta1.MsgMultiSend",
	}

	for _, msg := range bankMessages {
		if r.hasMessageAction(events, msg) {
			return true
		}
	}

	return false
}

// Rule 5: Has module="bank" attribute
func (r *TransferDetectionRules) hasModuleBank(events []models.Event) bool {
	for _, event := range events {
		if event.Type == "message" {
			for _, attr := range event.Attributes {
				if attr.Key == "module" && attr.Value == "bank" {
					return true
				}
			}
		}
	}
	return false
}

// Rule 6: Has MsgExec with bank operations
func (r *TransferDetectionRules) hasMsgExecWithBank(events []models.Event) bool {
	hasMsgExec := false
	hasBankOp := false

	for _, event := range events {
		if event.Type == "message" {
			for _, attr := range event.Attributes {
				// Check for MsgExec
				if attr.Key == "action" && attr.Value == "/cosmos.authz.v1beta1.MsgExec" {
					hasMsgExec = true
				}
				// Check for bank module or bank message within
				if attr.Key == "module" && attr.Value == "bank" {
					hasBankOp = true
				}
				if attr.Key == "action" && strings.Contains(attr.Value, "cosmos.bank") {
					hasBankOp = true
				}
			}
		}
		// Also check for transfer events within MsgExec
		if event.Type == "transfer" {
			hasBankOp = true
		}
	}

	return hasMsgExec && hasBankOp
}

// Helper: Check if events contain a specific message action
func (r *TransferDetectionRules) hasMessageAction(events []models.Event, action string) bool {
	for _, event := range events {
		if event.Type == "message" {
			for _, attr := range event.Attributes {
				if attr.Key == "action" && attr.Value == action {
					return true
				}
			}
		}
	}
	return false
}

// ExtractTransferDetails extracts sender, recipient, and amount from events
func (r *TransferDetectionRules) ExtractTransferDetails(events []models.Event) (sender, recipient, amount string) {
	// Priority 1: Get from transfer event
	for _, event := range events {
		if event.Type == "transfer" {
			for _, attr := range event.Attributes {
				switch attr.Key {
				case "sender":
					if sender == "" {
						sender = attr.Value
					}
				case "recipient":
					if recipient == "" {
						recipient = attr.Value
					}
				case "amount":
					if amount == "" {
						amount = attr.Value
					}
				}
			}
		}
	}

	// Priority 2: Get from coin_spent/coin_received
	if sender == "" || recipient == "" {
		for _, event := range events {
			if event.Type == "coin_spent" {
				for _, attr := range event.Attributes {
					if attr.Key == "spender" && sender == "" {
						sender = attr.Value
					}
					if attr.Key == "amount" && amount == "" {
						amount = attr.Value
					}
				}
			}
			if event.Type == "coin_received" {
				for _, attr := range event.Attributes {
					if attr.Key == "receiver" && recipient == "" {
						recipient = attr.Value
					}
				}
			}
		}
	}

	return
}

// GetAllTransferTypes returns all possible transfer type identifiers
func (r *TransferDetectionRules) GetAllTransferTypes() []string {
	return []string{
		"transfer",
		"transfer_exec",
		"multi_transfer",
		"/cosmos.bank.v1beta1.MsgSend",
		"/cosmos.bank.v1beta1.MsgMultiSend",
	}
}
