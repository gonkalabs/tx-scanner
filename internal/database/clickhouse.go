package database

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/gonkalabs/tx-scanner-go/internal/config"
	"github.com/gonkalabs/tx-scanner-go/internal/logger"
	"github.com/gonkalabs/tx-scanner-go/internal/models"
)

type ClickHouse struct {
	conn     driver.Conn
	logger   *logger.Logger
	database string
}

// table returns the fully-qualified transactions table name.
func (db *ClickHouse) table() string {
	return db.database + ".transactions"
}

// stateTable returns the fully-qualified scanner_state table name.
func (db *ClickHouse) stateTable() string {
	return db.database + ".scanner_state"
}

func NewClickHouse(cfg config.ClickHouseConfig, log *logger.Logger) (*ClickHouse, error) {
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)},
		Auth: clickhouse.Auth{
			Database: cfg.Database,
			Username: cfg.User,
			Password: cfg.Password,
		},
		Settings: clickhouse.Settings{
			"max_execution_time": 60,
		},
		DialTimeout: 10 * time.Second,
		Compression: &clickhouse.Compression{
			Method: clickhouse.CompressionLZ4,
		},
	})

	if err != nil {
		return nil, fmt.Errorf("failed to connect to ClickHouse: %w", err)
	}

	if err := conn.Ping(context.Background()); err != nil {
		return nil, fmt.Errorf("failed to ping ClickHouse: %w", err)
	}

	return &ClickHouse{
		conn:     conn,
		logger:   log,
		database: cfg.Database,
	}, nil
}

func (db *ClickHouse) InitSchema() error {
	ctx := context.Background()

	// Create database if not exists
	if err := db.conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE IF NOT EXISTS %s`, db.database)); err != nil {
		return fmt.Errorf("failed to create database: %w", err)
	}

	// Create transactions table with optimized schema for billions of records
	query := fmt.Sprintf(`
	CREATE TABLE IF NOT EXISTS %s (
		tx_hash String,
		block_height Int64,
		block_time DateTime64(3),
		tx_index Int32,
		tx_type String,
		success Bool,
		gas_used Int64,
		gas_wanted Int64,
		events String,
		sender String,
		recipient String,
		amount String,
		memo String,
		fee String,
		created_at DateTime64(3) DEFAULT now64()
	) ENGINE = MergeTree()
	PARTITION BY toYYYYMM(block_time)
	ORDER BY (block_height, tx_index, tx_hash)
	SETTINGS index_granularity = 8192;
	`, db.table())

	if err := db.conn.Exec(ctx, query); err != nil {
		return fmt.Errorf("failed to create transactions table: %w", err)
	}

	// Create index for tx_hash lookups
	indexQuery := fmt.Sprintf(`CREATE INDEX IF NOT EXISTS idx_tx_hash ON %s (tx_hash) TYPE bloom_filter GRANULARITY 1`, db.table())
	if err := db.conn.Exec(ctx, indexQuery); err != nil {
		db.logger.Warnf("Failed to create tx_hash index (may already exist): %v", err)
	}

	// Create index for sender lookups
	senderIndexQuery := fmt.Sprintf(`CREATE INDEX IF NOT EXISTS idx_sender ON %s (sender) TYPE bloom_filter GRANULARITY 1`, db.table())
	if err := db.conn.Exec(ctx, senderIndexQuery); err != nil {
		db.logger.Warnf("Failed to create sender index (may already exist): %v", err)
	}

	// Create index for recipient lookups
	recipientIndexQuery := fmt.Sprintf(`CREATE INDEX IF NOT EXISTS idx_recipient ON %s (recipient) TYPE bloom_filter GRANULARITY 1`, db.table())
	if err := db.conn.Exec(ctx, recipientIndexQuery); err != nil {
		db.logger.Warnf("Failed to create recipient index (may already exist): %v", err)
	}

	// Create scanner state table with bidirectional scanning support
	stateQuery := fmt.Sprintf(`
	CREATE TABLE IF NOT EXISTS %s (
		id Int8,
		forward_block Int64,
		backward_block Int64,
		updated_at DateTime64(3) DEFAULT now64()
	) ENGINE = ReplacingMergeTree(updated_at)
	ORDER BY id;
	`, db.stateTable())

	if err := db.conn.Exec(ctx, stateQuery); err != nil {
		return fmt.Errorf("failed to create scanner_state table: %w", err)
	}

	db.logger.Info("Database schema initialized successfully")
	return nil
}

func (db *ClickHouse) InsertTransactions(ctx context.Context, txs []models.Transaction) error {
	if len(txs) == 0 {
		return nil
	}

	batch, err := db.conn.PrepareBatch(ctx, fmt.Sprintf(`
		INSERT INTO %s (
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee
		)
	`, db.table()))
	if err != nil {
		return fmt.Errorf("failed to prepare batch: %w", err)
	}

	for _, tx := range txs {
		err := batch.Append(
			tx.TxHash,
			tx.BlockHeight,
			tx.BlockTime,
			tx.TxIndex,
			tx.TxType,
			tx.Success,
			tx.GasUsed,
			tx.GasWanted,
			tx.Events,
			tx.Sender,
			tx.Recipient,
			tx.Amount,
			tx.Memo,
			tx.Fee,
		)
		if err != nil {
			return fmt.Errorf("failed to append to batch: %w", err)
		}
	}

	if err := batch.Send(); err != nil {
		return fmt.Errorf("failed to send batch: %w", err)
	}

	return nil
}

func (db *ClickHouse) GetLatestTransactions(ctx context.Context, limit int, offset int) ([]models.Transaction, error) {
	query := fmt.Sprintf(`
		SELECT 
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE success = true
		ORDER BY block_height DESC, tx_index DESC
		LIMIT ? OFFSET ?
	`, db.table())

	rows, err := db.conn.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query transactions: %w", err)
	}
	defer rows.Close()

	var transactions []models.Transaction
	for rows.Next() {
		var tx models.Transaction
		if err := rows.Scan(
			&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
			&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
			&tx.Memo, &tx.Fee, &tx.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, tx)
	}

	return transactions, nil
}

func (db *ClickHouse) GetTransactionByHash(ctx context.Context, txHash string) (*models.Transaction, error) {
	query := fmt.Sprintf(`
		SELECT 
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE tx_hash = ?
		LIMIT 1
	`, db.table())

	var tx models.Transaction
	row := db.conn.QueryRow(ctx, query, txHash)
	if err := row.Scan(
		&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
		&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
		&tx.Memo, &tx.Fee, &tx.CreatedAt,
	); err != nil {
		return nil, fmt.Errorf("transaction not found: %w", err)
	}

	return &tx, nil
}

func (db *ClickHouse) GetTransactionsByAddress(ctx context.Context, address string, limit int, offset int) ([]models.Transaction, error) {
	// Use DISTINCT to handle duplicates and search sender/recipient only for speed
	query := fmt.Sprintf(`
		SELECT DISTINCT
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE sender = ? OR recipient = ?
		ORDER BY block_height DESC, tx_index DESC
		LIMIT ? OFFSET ?
	`, db.table())

	rows, err := db.conn.Query(ctx, query, address, address, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query transactions: %w", err)
	}
	defer rows.Close()

	var transactions []models.Transaction
	for rows.Next() {
		var tx models.Transaction
		if err := rows.Scan(
			&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
			&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
			&tx.Memo, &tx.Fee, &tx.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, tx)
	}

	return transactions, nil
}

func (db *ClickHouse) GetTransactionsByType(ctx context.Context, txType string, limit int, offset int) ([]models.Transaction, int64, error) {
	query := fmt.Sprintf(`
		SELECT 
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE tx_type = ? AND success = true
		ORDER BY block_height DESC, tx_index DESC
		LIMIT ? OFFSET ?
	`, db.table())

	rows, err := db.conn.Query(ctx, query, txType, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query transactions: %w", err)
	}
	defer rows.Close()

	var transactions []models.Transaction
	for rows.Next() {
		var tx models.Transaction
		if err := rows.Scan(
			&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
			&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
			&tx.Memo, &tx.Fee, &tx.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, tx)
	}

	// Get total count of transactions with this type
	var total uint64
	countRow := db.conn.QueryRow(ctx, fmt.Sprintf(`SELECT count() FROM %s WHERE tx_type = ? AND success = true`, db.table()), txType)
	if err := countRow.Scan(&total); err != nil {
		return transactions, 0, fmt.Errorf("failed to get count for type %s: %w", txType, err)
	}

	return transactions, int64(total), nil
}

func (db *ClickHouse) GetIBCTransactions(ctx context.Context, limit int, offset int) ([]models.Transaction, int64, error) {
	// Query transactions where amount contains 'ibc/' (case-insensitive)
	query := fmt.Sprintf(`
		SELECT 
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE lower(amount) LIKE '%%ibc/%%' AND success = true
		ORDER BY block_height DESC, tx_index DESC
		LIMIT ? OFFSET ?
	`, db.table())

	rows, err := db.conn.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query IBC transactions: %w", err)
	}
	defer rows.Close()

	var transactions []models.Transaction
	for rows.Next() {
		var tx models.Transaction
		if err := rows.Scan(
			&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
			&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
			&tx.Memo, &tx.Fee, &tx.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, tx)
	}

	// Get total count of IBC transactions
	var total uint64
	countRow := db.conn.QueryRow(ctx, fmt.Sprintf(`SELECT count() FROM %s WHERE lower(amount) LIKE '%%ibc/%%' AND success = true`, db.table()))
	if err := countRow.Scan(&total); err != nil {
		return transactions, 0, fmt.Errorf("failed to get IBC count: %w", err)
	}

	return transactions, int64(total), nil
}

func (db *ClickHouse) GetInferenceTransactions(ctx context.Context, limit int, offset int) ([]models.Transaction, int64, error) {
	query := fmt.Sprintf(`
		SELECT 
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE (lower(tx_type) LIKE '%%inference%%' OR lower(events) LIKE '%%inference%%') AND success = true
		ORDER BY block_height DESC, tx_index DESC
		LIMIT ? OFFSET ?
	`, db.table())

	rows, err := db.conn.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query inference transactions: %w", err)
	}
	defer rows.Close()

	var transactions []models.Transaction
	for rows.Next() {
		var tx models.Transaction
		if err := rows.Scan(
			&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
			&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
			&tx.Memo, &tx.Fee, &tx.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, tx)
	}

	var total uint64
	countRow := db.conn.QueryRow(ctx, fmt.Sprintf(`
		SELECT count() FROM %s 
		WHERE (lower(tx_type) LIKE '%%inference%%' OR lower(events) LIKE '%%inference%%') AND success = true
	`, db.table()))
	if err := countRow.Scan(&total); err != nil {
		return transactions, 0, fmt.Errorf("failed to get inference count: %w", err)
	}

	return transactions, int64(total), nil
}

func (db *ClickHouse) GetNativeTransfers(ctx context.Context, limit int, offset int) ([]models.Transaction, int64, error) {
	// Query transfer transactions WITHOUT IBC tokens
	query := fmt.Sprintf(`
		SELECT 
			tx_hash, block_height, block_time, tx_index, tx_type, success,
			gas_used, gas_wanted, events, sender, recipient, amount, memo, fee, created_at
		FROM %s
		WHERE tx_type = 'transfer' 
		  AND (amount NOT LIKE '%%ibc/%%' OR amount IS NULL OR amount = '')
		  AND success = true
		ORDER BY block_height DESC, tx_index DESC
		LIMIT ? OFFSET ?
	`, db.table())

	rows, err := db.conn.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query native transfers: %w", err)
	}
	defer rows.Close()

	var transactions []models.Transaction
	for rows.Next() {
		var tx models.Transaction
		if err := rows.Scan(
			&tx.TxHash, &tx.BlockHeight, &tx.BlockTime, &tx.TxIndex, &tx.TxType, &tx.Success,
			&tx.GasUsed, &tx.GasWanted, &tx.Events, &tx.Sender, &tx.Recipient, &tx.Amount,
			&tx.Memo, &tx.Fee, &tx.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, tx)
	}

	// Get total count of native transfers
	var total uint64
	countRow := db.conn.QueryRow(ctx, fmt.Sprintf(`
		SELECT count() FROM %s 
		WHERE tx_type = 'transfer' 
		  AND (amount NOT LIKE '%%ibc/%%' OR amount IS NULL OR amount = '')
		  AND success = true
	`, db.table()))
	if err := countRow.Scan(&total); err != nil {
		return transactions, 0, fmt.Errorf("failed to get native transfers count: %w", err)
	}

	return transactions, int64(total), nil
}

func (db *ClickHouse) GetTotalCount(ctx context.Context) (int64, error) {
	var count uint64
	row := db.conn.QueryRow(ctx, fmt.Sprintf(`SELECT count() FROM %s`, db.table()))
	if err := row.Scan(&count); err != nil {
		return 0, fmt.Errorf("failed to get total count: %w", err)
	}
	return int64(count), nil
}

func (db *ClickHouse) UpdateScannerState(ctx context.Context, lastBlock int64) error {
	query := fmt.Sprintf(`
		INSERT INTO %s (id, forward_block, backward_block, updated_at)
		VALUES (1, ?, 0, now64())
	`, db.stateTable())
	return db.conn.Exec(ctx, query, lastBlock)
}

func (db *ClickHouse) GetScannerState(ctx context.Context) (int64, error) {
	var lastBlock int64
	row := db.conn.QueryRow(ctx, fmt.Sprintf(`
		SELECT forward_block 
		FROM %s 
		WHERE id = 1 
		ORDER BY updated_at DESC 
		LIMIT 1
	`, db.stateTable()))
	if err := row.Scan(&lastBlock); err != nil {
		// If no state exists, return 0
		return 0, nil
	}
	return lastBlock, nil
}

// UpdateForwardState updates the forward scanning progress
func (db *ClickHouse) UpdateForwardState(ctx context.Context, forwardBlock int64) error {
	st := db.stateTable()
	query := fmt.Sprintf(`
		INSERT INTO %s (id, forward_block, backward_block, updated_at)
		SELECT 1, ?, COALESCE((SELECT backward_block FROM %s WHERE id = 1 ORDER BY updated_at DESC LIMIT 1), 0), now64()
	`, st, st)
	return db.conn.Exec(ctx, query, forwardBlock)
}

// UpdateBackwardState updates the backward scanning progress
func (db *ClickHouse) UpdateBackwardState(ctx context.Context, backwardBlock int64) error {
	st := db.stateTable()
	query := fmt.Sprintf(`
		INSERT INTO %s (id, forward_block, backward_block, updated_at)
		SELECT 1, COALESCE((SELECT forward_block FROM %s WHERE id = 1 ORDER BY updated_at DESC LIMIT 1), 0), ?, now64()
	`, st, st)
	return db.conn.Exec(ctx, query, backwardBlock)
}

// GetBidirectionalState returns both forward and backward scanning progress
func (db *ClickHouse) GetBidirectionalState(ctx context.Context) (forward int64, backward int64, err error) {
	row := db.conn.QueryRow(ctx, fmt.Sprintf(`
		SELECT forward_block, backward_block
		FROM %s 
		WHERE id = 1 
		ORDER BY updated_at DESC 
		LIMIT 1
	`, db.stateTable()))
	if err := row.Scan(&forward, &backward); err != nil {
		// If no state exists, return 0, 0
		return 0, 0, nil
	}
	return forward, backward, nil
}

// GetDailyTransferAmounts aggregates transfer amounts by day
// Returns amounts converted from the smallest denomination
// Uses DISTINCT to handle duplicate rows that may exist in the database
func (db *ClickHouse) GetDailyTransferAmounts(ctx context.Context, days int) ([]map[string]interface{}, error) {
	query := fmt.Sprintf(`
		SELECT 
			toDate(block_time) as date,
			count(DISTINCT (tx_hash, block_height, tx_index, sender, recipient, amount)) as transfer_count,
			sum(arrayReduce('sum', arrayMap(x -> toFloat64OrZero(x), extractAll(amount, '(\d+(\.\d+){0,1})\w+')))) / 
				count() * count(DISTINCT (tx_hash, block_height, tx_index, sender, recipient, amount)) as total_amount
		FROM %s
		WHERE tx_type = 'transfer' 
		  AND success = true
		  AND block_time >= now() - INTERVAL %d DAY
		  AND amount != ''
		  AND amount NOT LIKE '%%%%ibc/%%%%'
		GROUP BY date
		ORDER BY date ASC
	`, db.table(), days)

	rows, err := db.conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query daily transfer amounts: %w", err)
	}
	defer rows.Close()

	var results []map[string]interface{}
	for rows.Next() {
		var date time.Time
		var transferCount uint64
		var totalAmount float64

		if err := rows.Scan(&date, &transferCount, &totalAmount); err != nil {
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}

		results = append(results, map[string]interface{}{
			"date":           date.Format("2006-01-02"),
			"transfer_count": transferCount,
			"total_amount":   totalAmount,
		})
	}

	return results, nil
}

func (db *ClickHouse) Close() error {
	return db.conn.Close()
}
