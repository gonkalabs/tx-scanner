#!/bin/bash

# Test script for Transaction Scanner API

API_URL="${API_URL:-http://localhost:8080}"

echo "Transaction Scanner API Tests"
echo "=============================="
echo ""

# Colors
GREEN='\033[0;32m'
RED='\033[0;31m'
NC='\033[0m' # No Color

# Test health endpoint
echo "1. Testing Health Check..."
response=$(curl -s -w "\n%{http_code}" "$API_URL/api/v1/health")
http_code=$(echo "$response" | tail -n1)
body=$(echo "$response" | head -n-1)

if [ "$http_code" -eq 200 ]; then
    echo -e "${GREEN}✓ Health check passed${NC}"
    echo "Response: $body"
else
    echo -e "${RED}✗ Health check failed (HTTP $http_code)${NC}"
fi
echo ""

# Test stats endpoint
echo "2. Testing Stats..."
response=$(curl -s -w "\n%{http_code}" "$API_URL/api/v1/stats")
http_code=$(echo "$response" | tail -n1)
body=$(echo "$response" | head -n-1)

if [ "$http_code" -eq 200 ]; then
    echo -e "${GREEN}✓ Stats endpoint passed${NC}"
    echo "Response: $body"
else
    echo -e "${RED}✗ Stats endpoint failed (HTTP $http_code)${NC}"
fi
echo ""

# Test latest transactions
echo "3. Testing Latest Transactions (limit=5)..."
start_time=$(date +%s%3N)
response=$(curl -s -w "\n%{http_code}" "$API_URL/api/v1/transactions?limit=5")
end_time=$(date +%s%3N)
elapsed=$((end_time - start_time))
http_code=$(echo "$response" | tail -n1)
body=$(echo "$response" | head -n-1)

if [ "$http_code" -eq 200 ]; then
    echo -e "${GREEN}✓ Latest transactions passed${NC}"
    echo "Response time: ${elapsed}ms"
    echo "$body" | jq '.transactions | length' 2>/dev/null | xargs echo "Returned transactions:"

    if [ "$elapsed" -lt 1000 ]; then
        echo -e "${GREEN}✓ Response time < 1 second${NC}"
    else
        echo -e "${RED}✗ Response time >= 1 second${NC}"
    fi
else
    echo -e "${RED}✗ Latest transactions failed (HTTP $http_code)${NC}"
fi
echo ""

# Test pagination
echo "4. Testing Pagination (limit=10, offset=5)..."
response=$(curl -s -w "\n%{http_code}" "$API_URL/api/v1/transactions?limit=10&offset=5")
http_code=$(echo "$response" | tail -n1)

if [ "$http_code" -eq 200 ]; then
    echo -e "${GREEN}✓ Pagination test passed${NC}"
else
    echo -e "${RED}✗ Pagination test failed (HTTP $http_code)${NC}"
fi
echo ""

echo "=============================="
echo "Test suite completed!"
