#!/usr/bin/env bash
# issue-datapoints.sh — time to market and spend for an issue, or for every
# issue a release shipped (GitHub #1179; tenets §12). See issue_datapoints.py.
#   issue-datapoints.sh N [--post] [--json]
#   issue-datapoints.sh --release TAG [--post]
exec python3 -I "$(dirname "$0")/issue_datapoints.py" "$@"
