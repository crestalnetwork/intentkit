#!/bin/sh
# Rebuilds mocks.json (ABI + bytecode of contracts/Mocks.sol). Needs Foundry and jq.
set -eu
out=$(mktemp -d)
trap 'rm -r "$out"' EXIT
forge build --root contracts --contracts . --out "$out/out" --cache-path "$out/cache" --use 0.8.28 --optimize --silent
jq -cn '[inputs | {key: (input_filename | split("/") | last | rtrimstr(".json")), value: {abi, bytecode: .bytecode.object}}] | from_entries' \
  "$out"/out/Mocks.sol/Mock*.json > mocks.json
