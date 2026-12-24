#!/usr/bin/env bash
# Lists the database tables the API of a commit knows.
#
#   ./scripts/db-tables.sh <commit>
set -euo pipefail

git grep -hoE 'CREATE TABLE IF NOT EXISTS [a-z_]+' "$1" -- 'backend/internal/store/*.go' ':!*_test.go' |
  awk '{print $NF}' | sort -u
