package scanner

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gonkalabs/tx-scanner-go/internal/config"
	"github.com/gonkalabs/tx-scanner-go/internal/database"
	"github.com/gonkalabs/tx-scanner-go/internal/logger"
	"github.com/gonkalabs/tx-scanner-go/internal/models"
	"github.com/gonkalabs/tx-scanner-go/internal/parser"
	"github.com/gonkalabs/tx-scanner-go/internal/rpc"
)

type Scanner struct {
	cfg        *config.Config
	db         *database.ClickHouse
	logger     *logger.Logger
	rpcClient  *rpc.Client
	parser     *parser.Parser
	
	forwardBlock  int64 // Current position scanning forward (towards latest)
	backwardBlock int64 // Current position scanning backward (towards genesis)
	latestBlock   int64 // Latest block on the blockchain
	startBlock    int64 // Block where scanner started (used as starting point)
	mu            sync.RWMutex
}

func NewScanner(cfg *config.Config, db *database.ClickHouse, log *logger.Logger) *Scanner {
	return &Scanner{
		cfg:       cfg,
		db:        db,
		logger:    log,
		rpcClient: rpc.NewClient(cfg.RPCURL, cfg.RPCTimeout),
		parser:    parser.NewParser(),
	}
}

func (s *Scanner) Start(ctx context.Context) error {
	s.logger.Info("Starting bidirectional transaction scanner...")

	// Fetch latest block immediately
	latest, err := s.rpcClient.GetLatestBlockHeight(ctx)
	if err != nil {
		return fmt.Errorf("failed to get latest block height: %w", err)
	}
	
	s.mu.Lock()
	s.latestBlock = latest
	s.mu.Unlock()

	// Start background goroutine to update latest block
	go s.updateLatestBlock(ctx)

	// Get previous scanning state from database
	forwardState, backwardState, err := s.db.GetBidirectionalState(ctx)
	if err != nil {
		s.logger.Warnf("Failed to get scanner state: %v", err)
	}

	// Initialize scanning positions
	if forwardState == 0 && backwardState == 0 {
		// First time running - start from current blockchain height
		s.mu.Lock()
		s.startBlock = latest
		s.forwardBlock = latest
		s.backwardBlock = latest
		s.mu.Unlock()
		s.logger.Infof("🚀 Starting fresh scan from current block %d", latest)
		s.logger.Infof("   ⬆️  Forward scan: monitoring new blocks")
		s.logger.Infof("   ⬇️  Backward scan: indexing historical blocks")
	} else {
		// Resume from previous state
		s.mu.Lock()
		s.forwardBlock = forwardState
		s.backwardBlock = backwardState
		s.startBlock = forwardState // Use forward as reference
		s.mu.Unlock()
		s.logger.Infof("📍 Resuming scan from saved state")
		s.logger.Infof("   ⬆️  Forward position: %d (latest: %d)", forwardState, latest)
		s.logger.Infof("   ⬇️  Backward position: %d", backwardState)
	}

	// Start forward scanner (monitors new blocks)
	go s.scanForward(ctx)

	// Start backward scanner (indexes historical blocks)
	go s.scanBackward(ctx)

	// Keep the main goroutine alive
	<-ctx.Done()
	s.logger.Info("Scanner stopped")
	return nil
}

func (s *Scanner) updateLatestBlock(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			latest, err := s.rpcClient.GetLatestBlockHeight(ctx)
			if err != nil {
				s.logger.Errorf("Failed to get latest block: %v", err)
				continue
			}
			s.mu.Lock()
			s.latestBlock = latest
			s.mu.Unlock()
		}
	}
}

// scanForward monitors new blocks and scans forward
func (s *Scanner) scanForward(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Scanner.ScanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.scanForwardBatch(ctx); err != nil {
				s.logger.Errorf("⬆️  Forward scan error: %v", err)
			}
		}
	}
}

// scanBackward indexes historical blocks going backwards
func (s *Scanner) scanBackward(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Scanner.ScanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.scanBackwardBatch(ctx); err != nil {
				s.logger.Errorf("⬇️  Backward scan error: %v", err)
			}
		}
	}
}

func (s *Scanner) scanForwardBatch(ctx context.Context) error {
	s.mu.RLock()
	latest := s.latestBlock
	current := s.forwardBlock
	s.mu.RUnlock()

	if current >= latest {
		s.logger.Debugf("⬆️  Already at latest block %d", current)
		return nil
	}

	// Calculate how many blocks to scan
	blocksToScan := latest - current
	if blocksToScan > int64(s.cfg.Scanner.BatchSize) {
		blocksToScan = int64(s.cfg.Scanner.BatchSize)
	}

	// Calculate end block and ensure we don't exceed latest
	endBlock := current + blocksToScan
	if endBlock > latest {
		endBlock = latest
	}

	s.logger.Infof("⬆️  Forward: scanning blocks %d to %d (latest: %d)", current+1, endBlock, latest)

	// Scan blocks
	allTransactions, maxHeight, err := s.scanBlockRange(ctx, current+1, endBlock)
	if err != nil {
		return err
	}

	// Insert all transactions in batch
	if len(allTransactions) > 0 {
		if err := s.db.InsertTransactions(ctx, allTransactions); err != nil {
			return fmt.Errorf("failed to insert transactions: %w", err)
		}
		s.logger.Infof("⬆️  Forward: inserted %d transactions from %d blocks", len(allTransactions), blocksToScan)
	}

	// Update forward state only if we made progress
	if maxHeight > 0 && maxHeight > current {
		if err := s.db.UpdateForwardState(ctx, maxHeight); err != nil {
			s.logger.Errorf("Failed to update forward state: %v", err)
		}
		s.mu.Lock()
		s.forwardBlock = maxHeight
		s.mu.Unlock()
	} else if maxHeight == 0 {
		s.logger.Warnf("⬆️  Forward: no progress made, will retry next iteration")
	}

	return nil
}

func (s *Scanner) scanBackwardBatch(ctx context.Context) error {
	s.mu.RLock()
	current := s.backwardBlock
	s.mu.RUnlock()

	// Stop if we've reached genesis block
	if current <= 1 {
		s.logger.Debugf("⬇️  Reached genesis block")
		return nil
	}

	// Calculate how many blocks to scan backwards
	blocksToScan := int64(s.cfg.Scanner.BatchSize)
	startBlock := current - blocksToScan
	if startBlock < 1 {
		startBlock = 1
		blocksToScan = current - 1
	}

	if blocksToScan <= 0 {
		return nil
	}

	s.logger.Infof("⬇️  Backward: scanning blocks %d to %d", startBlock, current-1)

	// Scan blocks
	allTransactions, minHeight, err := s.scanBlockRange(ctx, startBlock, current-1)
	if err != nil {
		return err
	}

	// Insert all transactions in batch
	if len(allTransactions) > 0 {
		if err := s.db.InsertTransactions(ctx, allTransactions); err != nil {
			return fmt.Errorf("failed to insert transactions: %w", err)
		}
		s.logger.Infof("⬇️  Backward: inserted %d transactions from %d blocks", len(allTransactions), blocksToScan)
	}

	// Update backward state (use minHeight since we're going backwards)
	// Only update if we made progress (minHeight < current)
	if minHeight > 0 && minHeight < current {
		if err := s.db.UpdateBackwardState(ctx, minHeight); err != nil {
			s.logger.Errorf("Failed to update backward state: %v", err)
		}
		s.mu.Lock()
		s.backwardBlock = minHeight
		s.mu.Unlock()
	} else if minHeight == 0 {
		s.logger.Warnf("⬇️  Backward: no progress made, will retry next iteration")
	}

	return nil
}

// scanBlockRange scans a range of blocks and returns transactions and min/max height
func (s *Scanner) scanBlockRange(ctx context.Context, startHeight, endHeight int64) ([]models.Transaction, int64, error) {
	blocksToScan := endHeight - startHeight + 1

	// Create worker pool
	jobs := make(chan int64, blocksToScan)
	results := make(chan scanResult, blocksToScan)
	
	var wg sync.WaitGroup
	
	// Start workers
	numWorkers := s.cfg.Scanner.ConcurrentWorkers
	if blocksToScan < int64(numWorkers) {
		numWorkers = int(blocksToScan)
	}
	
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go s.worker(ctx, jobs, results, &wg)
	}

	// Send jobs
	for height := startHeight; height <= endHeight; height++ {
		jobs <- height
	}
	close(jobs)

	// Wait for workers to finish
	go func() {
		wg.Wait()
		close(results)
	}()

	// Collect results
	var allTransactions []models.Transaction
	var minHeight int64 = endHeight
	var maxHeight int64 = startHeight
	successCount := 0
	
	for result := range results {
		if result.err != nil {
			s.logger.Errorf("Error scanning block %d: %v", result.height, result.err)
			continue
		}
		successCount++
		allTransactions = append(allTransactions, result.transactions...)
		if result.height > maxHeight {
			maxHeight = result.height
		}
		if result.height < minHeight {
			minHeight = result.height
		}
	}

	// If no blocks were successfully scanned, return 0 to indicate no progress
	if successCount == 0 {
		s.logger.Warnf("No blocks successfully scanned in range %d to %d", startHeight, endHeight)
		return allTransactions, 0, nil
	}

	// Return appropriate height based on direction
	// For forward scanning, return maxHeight
	// For backward scanning, return minHeight
	if startHeight < endHeight {
		return allTransactions, maxHeight, nil
	}
	return allTransactions, minHeight, nil
}

type scanResult struct {
	height       int64
	transactions []models.Transaction
	err          error
}

func (s *Scanner) worker(ctx context.Context, jobs <-chan int64, results chan<- scanResult, wg *sync.WaitGroup) {
	defer wg.Done()

	for height := range jobs {
		select {
		case <-ctx.Done():
			return
		default:
			result := s.scanBlock(ctx, height)
			results <- result
		}
	}
}

func (s *Scanner) scanBlock(ctx context.Context, height int64) scanResult {
	// Get block header for timestamp
	blockHeader, err := s.rpcClient.GetBlockHeader(ctx, height)
	if err != nil {
		return scanResult{height: height, err: fmt.Errorf("failed to get block header: %w", err)}
	}

	// Get block results for transactions
	blockResult, err := s.rpcClient.GetBlockResults(ctx, height)
	if err != nil {
		return scanResult{height: height, err: fmt.Errorf("failed to get block results: %w", err)}
	}

	// Get block timestamp from the blockchain
	// This is the authoritative timestamp for this block
	blockTime := blockHeader.Result.Block.Header.Time.Time
	
	// Validate that we received a valid timestamp from RPC
	// Only log errors - NEVER replace blockchain timestamps with time.Now()
	if blockTime.IsZero() {
		s.logger.Errorf("Block %d returned zero timestamp from RPC - this indicates an RPC issue", height)
		return scanResult{height: height, err: fmt.Errorf("block %d has zero timestamp", height)}
	}
	
	// Unix() < 0 means before Jan 1, 1970 - this should never happen with blockchain data
	if blockTime.Unix() < 0 {
		s.logger.Errorf("Block %d has negative Unix timestamp: %v", height, blockTime)
		return scanResult{height: height, err: fmt.Errorf("block %d has invalid timestamp: %v", height, blockTime)}
	}

	// Parse transactions
	transactions, err := s.parser.ParseBlockTransactions(blockResult, blockTime)
	if err != nil {
		return scanResult{height: height, err: fmt.Errorf("failed to parse transactions: %w", err)}
	}

	if len(transactions) > 0 {
		s.logger.Debugf("Block %d: found %d transactions", height, len(transactions))
	}

	return scanResult{
		height:       height,
		transactions: transactions,
	}
}

func (s *Scanner) GetStatus() (forward int64, backward int64, latest int64, start int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.forwardBlock, s.backwardBlock, s.latestBlock, s.startBlock
}
