//go:build windows

package agentbench

// noFollow is 0 on Windows, which has no O_NOFOLLOW; writeEvidence still
// recreates each repeat's directory empty, so nothing an earlier run left
// there is followed (GitHub #1001).
const noFollow = 0
