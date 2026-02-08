package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gonkalabs/tx-scanner-go/internal/api"
	"github.com/gonkalabs/tx-scanner-go/internal/config"
	"github.com/gonkalabs/tx-scanner-go/internal/database"
	"github.com/gonkalabs/tx-scanner-go/internal/logger"
	"github.com/gonkalabs/tx-scanner-go/internal/rpc"
	"github.com/gonkalabs/tx-scanner-go/internal/scanner"
	"github.com/joho/godotenv"
)

func main() {
	// Load .env file if it exists
	_ = godotenv.Load()

	// Initialize logger
	logger := logger.NewLogger()
	defer logger.Sync()

	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	logger.Info("Starting Transaction Scanner")
	logger.Infof("RPC URL: %s", cfg.RPCURL)
	logger.Infof("ClickHouse: %s:%d", cfg.ClickHouse.Host, cfg.ClickHouse.Port)

	// Initialize database
	db, err := database.NewClickHouse(cfg.ClickHouse, logger)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer db.Close()

	// Initialize database schema
	if err := db.InitSchema(); err != nil {
		log.Fatalf("Failed to initialize database schema: %v", err)
	}

	logger.Info("Database initialized successfully")

	// Initialize RPC client for blockchain queries
	rpcClient := rpc.NewClient(cfg.RPCURL, cfg.RPCTimeout)
	logger.Info("RPC client initialized")

	// Create scanner
	txScanner := scanner.NewScanner(cfg, db, logger)

	// Create API server with RPC client for fallback queries
	apiServer := api.NewServer(cfg, db, rpcClient, logger)

	// Context for graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start scanner in background
	go func() {
		if err := txScanner.Start(ctx); err != nil {
			logger.Errorf("Scanner error: %v", err)
		}
	}()

	// Start API server in background
	go func() {
		if err := apiServer.Start(); err != nil {
			logger.Errorf("API server error: %v", err)
		}
	}()

	logger.Info("Service started successfully")

	// Wait for interrupt signal
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	<-sigChan

	logger.Info("Shutting down gracefully...")

	// Cancel context to stop scanner
	cancel()

	// Give services time to shut down
	time.Sleep(2 * time.Second)

	logger.Info("Shutdown complete")
}
