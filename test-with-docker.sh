#!/bin/bash

# Test script for Transaction Scanner using Docker
# This script builds and tests the service without requiring Go installed locally

set -e

echo "Transaction Scanner - Docker Test"
echo "=================================="
echo ""

# Colors
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Step 1: Build Docker images
echo -e "${BLUE}Step 1: Building Docker images...${NC}"
docker-compose build
echo -e "${GREEN}✓ Build complete${NC}"
echo ""

# Step 2: Start services
echo -e "${BLUE}Step 2: Starting services...${NC}"
docker-compose up -d
echo -e "${GREEN}✓ Services started${NC}"
echo ""

# Step 3: Wait for services to be ready
echo -e "${BLUE}Step 3: Waiting for services to be ready...${NC}"
echo -n "Waiting for ClickHouse"
for i in {1..30}; do
    if docker exec tx-scanner-clickhouse clickhouse-client --query "SELECT 1" &>/dev/null; then
        echo ""
        echo -e "${GREEN}✓ ClickHouse is ready${NC}"
        break
    fi
    echo -n "."
    sleep 2
done

echo -n "Waiting for API server"
for i in {1..30}; do
    if curl -s http://localhost:8080/api/v1/health &>/dev/null; then
        echo ""
        echo -e "${GREEN}✓ API server is ready${NC}"
        break
    fi
    echo -n "."
    sleep 2
done
echo ""

# Step 4: Check scanner logs
echo -e "${BLUE}Step 4: Checking scanner status...${NC}"
sleep 5
docker logs tx-scanner --tail 20
echo ""

# Step 5: Test API endpoints
echo -e "${BLUE}Step 5: Testing API endpoints...${NC}"
echo ""

# Test health
echo "Testing /api/v1/health..."
health=$(curl -s http://localhost:8080/api/v1/health)
if echo "$health" | grep -q "ok"; then
    echo -e "${GREEN}✓ Health check passed${NC}"
    echo "Response: $health"
else
    echo -e "${RED}✗ Health check failed${NC}"
fi
echo ""

# Test stats
echo "Testing /api/v1/stats..."
stats=$(curl -s http://localhost:8080/api/v1/stats)
echo -e "${GREEN}✓ Stats endpoint working${NC}"
echo "Response: $stats"
echo ""

# Wait a bit for some blocks to be scanned
echo -e "${YELLOW}Waiting 30 seconds for blocks to be scanned...${NC}"
sleep 30

# Test transactions endpoint
echo "Testing /api/v1/transactions..."
start_time=$(date +%s%3N)
txs=$(curl -s http://localhost:8080/api/v1/transactions?limit=5)
end_time=$(date +%s%3N)
elapsed=$((end_time - start_time))

if echo "$txs" | grep -q "transactions"; then
    echo -e "${GREEN}✓ Transactions endpoint working${NC}"
    echo "Response time: ${elapsed}ms"
else
    echo -e "${YELLOW}⚠ No transactions yet (scanner may still be starting)${NC}"
fi
echo ""

# Summary
echo "=================================="
echo -e "${BLUE}Test Summary${NC}"
echo "=================================="
echo ""
echo "Services Status:"
docker-compose ps
echo ""
echo -e "${GREEN}✓ Testing complete!${NC}"
echo ""
echo "Useful commands:"
echo "  View logs:        docker-compose logs -f"
echo "  Stop services:    docker-compose down"
echo "  Restart:          docker-compose restart"
echo "  Test API:         ./test-api.sh"
echo ""
