---
workflowId: ibkr-baseline-v1
displayName: 'IBKR: hold-and-refresh baseline (paper)'
description: 'Holds the project''s target list in equal slots. One code step; no model decides.'
version: '1.0'
author: 'Vornik operators'
license: Proprietary
entrypoint: rebalance
maxStepVisits: 1
maxIterations: 2
maxWallClock: 10m
steps:
  # GitHub #1160: the baseline's orders are placed by code from
  # trading.hold_refresh in the project's config.
  rebalance:
    type: system
    handler: trading.hold_refresh
    on_success: done
    timeout: 6m
terminals:
  done:
    status: COMPLETED
---

# IBKR hold-and-refresh baseline v1.0

Design: `https://docs.vornik.io`.

Each run, inside US regular hours, the step sells what the sleeve holds that
is not a target, then buys each target it does not hold at one slot's
capital, with a fixed stop. It buys nothing while a sell is working, from a
list older than 100 days, or of a symbol already bought and closed since the
refresh. The targets change only by a config change, once a quarter.
