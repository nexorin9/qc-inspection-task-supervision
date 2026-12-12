#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
LOG_DIR="$ROOT/../logs"
mkdir -p "$LOG_DIR"

cd "$ROOT"

run_logged() {
  local name="$1"
  shift
  echo "== ${name} =="
  "$@" >"${LOG_DIR}/${name}.log" 2>&1 || {
    echo "FAIL: ${name}，日志 ${LOG_DIR}/${name}.log"
    tail -40 "${LOG_DIR}/${name}.log"
    exit 1
  }
  echo "PASS: ${name}，日志 ${LOG_DIR}/${name}.log"
}

run_logged final-go-build go build ./...
run_logged final-go-test go test ./...
run_logged final-go-race go test -race ./internal/...
run_logged final-ui-audit python3 ../cf_ui_ref.py --audit .
run_logged final-replay go run ./cmd/qc-supervisor replay --batch 示例批次 --now 2026-11-21T09:00:00+08:00

echo "全部验证通过。"
