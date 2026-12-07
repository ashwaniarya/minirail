#!/bin/bash
cd /workspace
export DOMAIN=localhost
export ADMIN_PASSWORD=admin
export WEBHOOK_SECRET=test-secret
export GITHUB_TOKEN=
export PG_ADMIN_URL=postgresql://postgres:testpass123@127.0.0.1:5432/postgres
export REGISTRY=localhost:5000
export DATA_DIR=./data-test
export CADDY_ADMIN_URL=http://localhost:2019
export ADDR=:8080
export SCHEME=http
export BUILD_DIR=./builds-test

./minirail
