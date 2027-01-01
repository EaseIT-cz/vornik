package forge

// Feature is one row of the capability matrix (docs/public/features/forge.md;
// forge-provider-design.md §10.6a, GitHub #1138).
type Feature struct {
	Name string
	// has tests for the optional interface behind the feature. Nil: it rests
	// on ForgeProvider alone, so every provider has it.
	has func(ForgeProvider) bool
}

func implements[T any](p ForgeProvider) bool { _, ok := p.(T); return ok }

// The optional features. A provider has one when it implements its interface.
var (
	FeatureCIOutcomes    = Feature{"Pipeline outcomes in a review", implements[CIReader]}
	FeatureCommitStatus  = Feature{"Vornik's own status on the commit", implements[CheckRunPoster]}
	FeatureThreadReplies = Feature{"Answers to mentions through a reply workflow", implements[ThreadReplier]}
	FeatureReadIssues    = Feature{"Agents read issues", implements[IssueReader]}
	FeatureWriteIssues   = Feature{"Agents label issues and close duplicates", implements[IssueWriter]}
	FeatureIssueComments = Feature{"Agents comment on issues", implements[IssueCommenter]}
	FeatureMissionDrafts = Feature{"A mission takes issues and works on its drafts", func(p ForgeProvider) bool {
		return implements[IssueReader](p) && implements[BranchReader](p) && implements[DraftReader](p)
	}}
	// No interface: the backlog tick names the repository from the project's
	// github block (internal/autonomy), so only GitHub has it.
	FeatureBacklogDrafts = Feature{"A backlog item becomes a draft change", func(p ForgeProvider) bool { return p.Name() == ProviderGitHub }}
	FeatureGrooming      = Feature{"Weekly grooming: moved labels, labels with evidence, approved closes", implements[IssueGroomer]}
	FeatureCustomerLines = Feature{"Weekly grooming: customer lines", implements[CustomerLiner]}
)

// Features lists the rows in the order of the page.
var Features = []Feature{
	{Name: "Review of a pull or merge request, and again after new commits"},
	{Name: "A labelled issue becomes a draft change"},
	FeatureBacklogDrafts,
	{Name: "Comment commands: review, full review, pause, resume"},
	FeatureCIOutcomes, FeatureCommitStatus, FeatureThreadReplies, FeatureReadIssues, FeatureWriteIssues,
	FeatureIssueComments, FeatureMissionDrafts, FeatureGrooming, FeatureCustomerLines,
}

var described = map[string]ForgeProvider{}

// Describe records what provider name can do. p is only asked for its
// interfaces and its name, so a nil *Provider will do. Called from an impl's init().
func Describe(name string, p ForgeProvider) { described[name] = p }

// Supports reports whether the provider has the feature. known is false for a
// provider this binary does not hold.
func Supports(provider string, f Feature) (yes, known bool) {
	p, known := described[provider]
	return known && (f.has == nil || f.has(p)), known
}
