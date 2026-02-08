package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gonkalabs/tx-scanner-go/internal/config"
	"github.com/gonkalabs/tx-scanner-go/internal/database"
	"github.com/gonkalabs/tx-scanner-go/internal/logger"
	"github.com/gonkalabs/tx-scanner-go/internal/models"
	"github.com/gonkalabs/tx-scanner-go/internal/parser"
	"github.com/gonkalabs/tx-scanner-go/internal/rpc"
)

type Server struct {
	cfg       *config.Config
	db        *database.ClickHouse
	rpcClient *rpc.Client
	logger    *logger.Logger
	router    *gin.Engine
	
	// Concurrency control for RPC fallback requests
	rpcSemaphore chan struct{}
	activeRPC    int32
	rpcMutex     sync.Mutex
}

func NewServer(cfg *config.Config, db *database.ClickHouse, rpcClient *rpc.Client, log *logger.Logger) *Server {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(corsMiddleware())
	router.Use(loggingMiddleware(log))

	s := &Server{
		cfg:          cfg,
		db:           db,
		rpcClient:    rpcClient,
		logger:       log,
		router:       router,
		rpcSemaphore: make(chan struct{}, 20), // Max 20 concurrent RPC fallback requests
	}

	s.setupRoutes()
	return s
}

func (s *Server) setupRoutes() {
	api := s.router.Group("/api/v1")
	{
		// Health check
		api.GET("/health", s.healthCheck)
		
		// Transaction endpoints
		api.GET("/transactions", s.getTransactions)
		api.GET("/transactions/latest", s.getLatestTransactions)  // Must be before :hash route
		api.GET("/transactions/:hash", s.getTransactionByHash)
		api.GET("/transactions/address/:address", s.getTransactionsByAddress)
		api.GET("/transactions/type/:type", s.getTransactionsByType)
		api.GET("/transactions/ibc", s.getIBCTransactions)                    // Cross-chain IBC transactions
		api.GET("/transactions/inference", s.getInferenceTransactions)         // Inference-related transactions
		api.GET("/transactions/native-transfers", s.getNativeTransfers)      // Native transfers (no IBC)
		
		// Transfer endpoints (aliases for native-transfers)
		api.GET("/transfers/latest", s.getLatestTransfers)  // Latest native transfers
		
		// Stats
		api.GET("/stats", s.getStats)
		api.GET("/stats/daily-transfers", s.getDailyTransfers)
	}
}

func (s *Server) Start() error {
	addr := fmt.Sprintf("%s:%s", s.cfg.API.Host, s.cfg.API.Port)
	s.logger.Infof("Starting API server on %s", addr)
	return s.router.Run(addr)
}

func (s *Server) healthCheck(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status": "ok",
		"time":   time.Now().Unix(),
	})
}

func (s *Server) getTransactions(c *gin.Context) {
	startTime := time.Now()
	
	// Parse pagination parameters
	limit := parseInt(c.DefaultQuery("limit", "50"), 50)
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)
	
	// Limit maximum results
	if limit > 1000 {
		limit = 1000
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	transactions, err := s.db.GetLatestTransactions(ctx, limit, offset)
	if err != nil {
		s.logger.Errorf("Failed to get transactions: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transactions"})
		return
	}

	total, _ := s.db.GetTotalCount(ctx)

	duration := time.Since(startTime)
	s.logger.Infof("GET /transactions - returned %d results in %v", len(transactions), duration)

	c.JSON(http.StatusOK, gin.H{
		"transactions": transactions,
		"total":        total,
		"limit":        limit,
		"offset":       offset,
		"query_time":   duration.Milliseconds(),
	})
}

func (s *Server) getLatestTransactions(c *gin.Context) {
	// Alias for getTransactions - same functionality
	// This endpoint exists to prevent "latest" from being treated as a transaction hash
	s.getTransactions(c)
}

func (s *Server) getTransactionByHash(c *gin.Context) {
	startTime := time.Now()
	hash := c.Param("hash")

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	// STEP 1: Try to fetch from ClickHouse first (FAST!)
	tx, err := s.db.GetTransactionByHash(ctx, hash)
	if err == nil {
		// Found in ClickHouse!
		duration := time.Since(startTime)
		s.logger.Infof("GET /transactions/%s - found in ClickHouse in %v", hash, duration)

		c.JSON(http.StatusOK, gin.H{
			"transaction": tx,
			"data_source": "clickhouse",
			"query_time":  duration.Milliseconds(),
		})
		return
	}

	// STEP 2: Not in ClickHouse - try to fetch from blockchain via RPC
	// Use semaphore to limit concurrent RPC requests (prevents overwhelming the RPC node)
	s.logger.Infof("Transaction %s not in ClickHouse, fetching from blockchain...", hash)
	
	// Try to acquire semaphore (non-blocking check first)
	select {
	case s.rpcSemaphore <- struct{}{}:
		// Acquired semaphore, proceed with RPC call
		defer func() { <-s.rpcSemaphore }() // Release when done
		
		blockResult, blockHeader, height, txIndex, rpcErr := s.rpcClient.GetTransactionByHash(ctx, hash)
		if rpcErr != nil {
			s.logger.Errorf("Failed to fetch transaction %s from blockchain: %v", hash, rpcErr)
			c.JSON(http.StatusNotFound, gin.H{
				"error": "Transaction not found in database or blockchain",
				"details": rpcErr.Error(),
			})
			return
		}
		
		// Continue with parsing (moved below)
		// STEP 3: Parse the transaction from blockchain data
		if txIndex >= int32(len(blockResult.Result.TxsResults)) {
			s.logger.Errorf("Transaction index %d out of range for block %d", txIndex, height)
			c.JSON(http.StatusNotFound, gin.H{"error": "Transaction index out of range"})
			return
		}

	txResult := blockResult.Result.TxsResults[txIndex]
	blockTime := blockHeader.Result.Block.Header.Time.Time

		// Parse transaction details from events using parser
		// We'll need to call ParseBlockTransactions on a synthetic block result
		// or directly extract the data ourselves
		txParser := parser.NewParser()
		
		// Create a synthetic block result with just this transaction
		syntheticBlock := &models.BlockResult{
			Result: struct {
				Height              string             `json:"height"`
				TxsResults          []models.TxResult  `json:"txs_results"`
				FinalizeBlockEvents []models.Event     `json:"finalize_block_events"`
			}{
				Height:     fmt.Sprintf("%d", height),
				TxsResults: []models.TxResult{txResult},
			},
		}
		
		parsedTxs, err := txParser.ParseBlockTransactions(syntheticBlock, blockTime)
		if err != nil || len(parsedTxs) == 0 {
			s.logger.Errorf("Failed to parse transaction: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse transaction"})
			return
		}
		
		parsedTx := parsedTxs[0]
		
		// Override the hash with the actual transaction hash (not the generated one)
		parsedTx.TxHash = hash
		parsedTx.TxIndex = txIndex

		duration := time.Since(startTime)
		s.logger.Infof("GET /transactions/%s - fetched from blockchain in %v", hash, duration)

		c.JSON(http.StatusOK, gin.H{
			"transaction": parsedTx,
			"data_source": "blockchain_rpc",
			"query_time":  duration.Milliseconds(),
			"message":     "Transaction fetched from blockchain (not yet indexed in database)",
		})
		
	default:
		// Too many concurrent RPC requests, return 503 Service Unavailable
		s.logger.Warnf("RPC fallback limit reached for transaction %s", hash)
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "Too many concurrent blockchain queries, please try again in a moment",
			"message": "The transaction may not be indexed yet. Please wait a moment and retry.",
		})
		return
	}

}

func (s *Server) getTransactionsByAddress(c *gin.Context) {
	startTime := time.Now()
	address := c.Param("address")
	
	limit := parseInt(c.DefaultQuery("limit", "50"), 50)
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)
	
	if limit > 1000 {
		limit = 1000
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	transactions, err := s.db.GetTransactionsByAddress(ctx, address, limit, offset)
	if err != nil {
		s.logger.Errorf("Failed to get transactions for address %s: %v", address, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transactions"})
		return
	}

	duration := time.Since(startTime)
	s.logger.Infof("GET /transactions/address/%s - returned %d results in %v", address, len(transactions), duration)

	c.JSON(http.StatusOK, gin.H{
		"transactions": transactions,
		"address":      address,
		"limit":        limit,
		"offset":       offset,
		"query_time":   duration.Milliseconds(),
	})
}

func (s *Server) getTransactionsByType(c *gin.Context) {
	startTime := time.Now()
	txType := c.Param("type")
	
	limit := parseInt(c.DefaultQuery("limit", "50"), 50)
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)
	
	if limit > 1000 {
		limit = 1000
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	transactions, total, err := s.db.GetTransactionsByType(ctx, txType, limit, offset)
	if err != nil {
		s.logger.Errorf("Failed to get transactions for type %s: %v", txType, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transactions"})
		return
	}

	duration := time.Since(startTime)
	s.logger.Infof("GET /transactions/type/%s - returned %d results in %v", txType, len(transactions), duration)

	c.JSON(http.StatusOK, gin.H{
		"transactions": transactions,
		"total":        total,
		"type":         txType,
		"limit":        limit,
		"offset":       offset,
		"query_time":   duration.Milliseconds(),
	})
}

func (s *Server) getIBCTransactions(c *gin.Context) {
	startTime := time.Now()
	
	// Parse pagination parameters
	limit := parseInt(c.DefaultQuery("limit", "50"), 50)
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)
	
	if limit > 1000 {
		limit = 1000
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// Query transactions where amount contains 'ibc/'
	transactions, total, err := s.db.GetIBCTransactions(ctx, limit, offset)
	if err != nil {
		s.logger.Errorf("Failed to get IBC transactions: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch IBC transactions"})
		return
	}

	duration := time.Since(startTime)
	s.logger.Infof("GET /transactions/ibc - returned %d results in %v", len(transactions), duration)

	c.JSON(http.StatusOK, gin.H{
		"transactions": transactions,
		"total":        total,
		"limit":        limit,
		"offset":       offset,
		"query_time":   duration.Milliseconds(),
	})
}

func (s *Server) getInferenceTransactions(c *gin.Context) {
	startTime := time.Now()

	limit := parseInt(c.DefaultQuery("limit", "50"), 50)
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)

	if limit > 1000 {
		limit = 1000
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	transactions, total, err := s.db.GetInferenceTransactions(ctx, limit, offset)
	if err != nil {
		s.logger.Errorf("Failed to get inference transactions: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch inference transactions"})
		return
	}

	duration := time.Since(startTime)
	s.logger.Infof("GET /transactions/inference - returned %d results in %v", len(transactions), duration)

	c.JSON(http.StatusOK, gin.H{
		"transactions": transactions,
		"total":        total,
		"limit":        limit,
		"offset":       offset,
		"query_time":   duration.Milliseconds(),
	})
}

func (s *Server) getNativeTransfers(c *gin.Context) {
	startTime := time.Now()
	
	// Parse pagination parameters
	limit := parseInt(c.DefaultQuery("limit", "50"), 50)
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)
	
	if limit > 1000 {
		limit = 1000
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	// Query transfer transactions WITHOUT IBC tokens
	transactions, total, err := s.db.GetNativeTransfers(ctx, limit, offset)
	if err != nil {
		s.logger.Errorf("Failed to get native transfers: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch native transfers"})
		return
	}

	duration := time.Since(startTime)
	s.logger.Infof("GET /transactions/native-transfers - returned %d results in %v", len(transactions), duration)

	c.JSON(http.StatusOK, gin.H{
		"transactions": transactions,
		"total":        total,
		"limit":        limit,
		"offset":       offset,
		"query_time":   duration.Milliseconds(),
	})
}

func (s *Server) getLatestTransfers(c *gin.Context) {
	// Alias for getNativeTransfers - same functionality
	// This endpoint exists to prevent "latest" from being treated as a transaction hash
	s.getNativeTransfers(c)
}

func (s *Server) getStats(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	total, err := s.db.GetTotalCount(ctx)
	if err != nil {
		s.logger.Errorf("Failed to get stats: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch stats"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"total_transactions": total,
		"timestamp":          time.Now().Unix(),
	})
}

func (s *Server) getDailyTransfers(c *gin.Context) {
	startTime := time.Now()
	
	// Parse days parameter (default 30 days)
	days := parseInt(c.DefaultQuery("days", "30"), 30)
	
	// Limit to reasonable range
	if days > 365 {
		days = 365
	}
	if days < 1 {
		days = 1
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	dailyData, err := s.db.GetDailyTransferAmounts(ctx, days)
	if err != nil {
		s.logger.Errorf("Failed to get daily transfer amounts: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch daily transfer amounts"})
		return
	}

	duration := time.Since(startTime)
	s.logger.Infof("GET /stats/daily-transfers - returned %d days in %v", len(dailyData), duration)

	c.JSON(http.StatusOK, gin.H{
		"daily_transfers": dailyData,
		"days":            days,
		"query_time":      duration.Milliseconds(),
	})
}

func parseInt(s string, defaultValue int) int {
	if v, err := strconv.Atoi(s); err == nil {
		return v
	}
	return defaultValue
}

func corsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, accept, origin, Cache-Control, X-Requested-With")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS, GET, PUT, DELETE")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	}
}

func loggingMiddleware(log *logger.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		raw := c.Request.URL.RawQuery

		c.Next()

		latency := time.Since(start)
		statusCode := c.Writer.Status()

		if raw != "" {
			path = path + "?" + raw
		}

		log.Infof("%s %s %d %v", c.Request.Method, path, statusCode, latency)
	}
}
