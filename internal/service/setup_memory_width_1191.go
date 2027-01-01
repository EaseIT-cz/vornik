package service

import (
	"context"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/onboarding"
)

// withColumnWidth gives a setup validator this database's memory column
// width, read on each check (GitHub #1191).
func (c *Container) withColumnWidth(v onboarding.MemoryValidator) onboarding.MemoryValidator {
	return v.WithColumnWidth(func(ctx context.Context) (int, error) {
		return memory.EmbeddingColumnWidth(ctx, c.DB)
	})
}

// projectsWithVectors lists the projects a model change leaves to re-embed.
// Only PostgreSQL stores vectors.
func (c *Container) projectsWithVectors(ctx context.Context) ([]string, error) {
	if c.DB == nil || c.Config.Database.Driver == "sqlite" {
		return nil, nil
	}
	return memory.ProjectsWithVectors(ctx, c.DB)
}

// memoryConfig maps the daemon's memory settings to the memory package's. The
// caller resolves the endpoint, key, region and pricing.
func memoryConfig(cfg *config.Config) memory.Config {
	return memory.Config{
		Enabled:                true,
		EmbeddingProvider:      cfg.Memory.EmbeddingProvider,
		EmbeddingModel:         cfg.Memory.EmbeddingModel,
		BedrockRegion:          cfg.Memory.Bedrock.Region,
		EmbeddingDimension:     cfg.Memory.EmbeddingDimension,
		EmbeddingShorten:       cfg.Memory.EmbeddingShorten,
		ChunkTokens:            cfg.Memory.ChunkTokens,
		ChunkOverlap:           cfg.Memory.ChunkOverlap,
		WorkerConcurrency:      cfg.Memory.WorkerConcurrency,
		EmbeddingCacheEnabled:  cfg.Memory.EmbeddingCacheEnabled,
		ResponseCacheEnabled:   cfg.Memory.ResponseCacheEnabled,
		RetrievalRouting:       retrievalRoutingConfig(cfg.Memory.RetrievalRouting),
		PublicSourcePrefixes:   cfg.Memory.PublicSourcePrefixes,
		SearchCandidatesPerArm: cfg.Memory.SearchCandidatesPerArm,
	}
}
