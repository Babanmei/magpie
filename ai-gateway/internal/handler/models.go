package handler

import (
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"
)

func (s *Server) listModels(c *gin.Context) {
	ms, err := s.store.Models(c.Request.Context(), false)
	if err != nil {
		failErr(c, err)
		return
	}
	out := []gin.H{}
	for _, m := range ms {
		out = append(out, gin.H{"model": m.Model, "provider": m.Provider, "display_name": m.DisplayName,
			"supports_image": m.SupportsImage, "supports_pdf": m.SupportsPDF, "supports_tools": m.SupportsTools,
			"context_window": m.ContextWindow, "max_output_tokens": m.MaxOutputTokens, "credit_multiplier": m.Multiplier})
	}
	c.JSON(http.StatusOK, gin.H{"models": out})
}

var monthRe = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

func (s *Server) myUsage(c *gin.Context) {
	p, ctx := profile(c), c.Request.Context()
	total, err := s.store.Usage(ctx, "total", "", p.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	byModel, err := s.store.Usage(ctx, "model", "", p.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	reserved, err := s.store.ReservedTokens(ctx, p.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"monthly_token_limit": p.Limit, "tokens_used_month": p.Used, "tokens_reserved": reserved,
		"total": total, "by_model": byModel})
}
