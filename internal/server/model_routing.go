package server

import (
	"fmt"
	"net/http"
	"strings"

	"agy_acp/internal/acp"
	"agy_acp/internal/config"
	"agy_acp/internal/openai"
)

const autoNormalThoughtLevel = "medium"

type routeError struct {
	Status  int
	Code    string
	Message string
}

func (e *routeError) Error() string {
	return e.Message
}

type routedModelTarget struct {
	Mode            string
	BaseModelID     string
	UpstreamModelID string
	ResolvedEffort  string
	UsedAuto        bool
}

func extractRequestedReasoningEffort(req *openai.ChatCompletionRequest) (effort string, isAuto bool, err *routeError) {
	e1 := strings.ToLower(strings.TrimSpace(req.ReasoningEffort))
	e2 := ""
	if req.Reasoning != nil {
		e2 = strings.ToLower(strings.TrimSpace(req.Reasoning.Effort))
	}
	if e1 != "" && e2 != "" && e1 != e2 {
		return "", false, &routeError{
			Status:  http.StatusBadRequest,
			Code:    "conflicting_reasoning_effort",
			Message: fmt.Sprintf("conflicting reasoning effort values: reasoning_effort=%q vs reasoning.effort=%q", e1, e2),
		}
	}
	effort = e1
	if effort == "" {
		effort = e2
	}
	if effort == "" || effort == "auto" {
		return effort, true, nil
	}
	return effort, false, nil
}

// resolveModelRoute maps a client-requested base model (or configured alias) and thinking level
// strictly onto the corresponding upstream ACP model ID.
//
// Rules:
//   - Direct requests for hidden thinking-level variants (e.g. `gemini-4-neon-high`) are rejected (400).
//   - Unknown models are rejected (400).
//   - Auto thinking level (omitted or "auto") routes thinking models to upstream `medium` (normal level)
//     and non-thinking models directly to themselves.
//   - Explicit thinking levels must strictly exist in the target model's upstream variants; otherwise 400.
func resolveModelRoute(cfg config.Config, r *http.Request, req *openai.ChatCompletionRequest, catalog acp.ModelCatalog) (routedModelTarget, *routeError) {
	mode := cfg.DefaultMode
	trimmed := strings.TrimSpace(req.Model)

	if strings.HasSuffix(trimmed, ":agent") {
		mode = config.ModeAgent
		trimmed = strings.TrimSuffix(trimmed, ":agent")
	} else if strings.HasSuffix(trimmed, ":gateway") {
		mode = config.ModeGateway
		trimmed = strings.TrimSuffix(trimmed, ":gateway")
	}

	if hdr := strings.ToLower(strings.TrimSpace(r.Header.Get("X-AGY-Mode"))); hdr != "" {
		mode = hdr
	}
	if !config.IsValidMode(mode) {
		return routedModelTarget{}, &routeError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_mode",
			Message: fmt.Sprintf("invalid mode %q: expected gateway or agent", mode),
		}
	}

	effort, isAuto, effortErr := extractRequestedReasoningEffort(req)
	if effortErr != nil {
		return routedModelTarget{}, effortErr
	}

	var (
		target      = trimmed
		fromAlias   bool
		fromDefault bool
	)
	if target != "" {
		if aliased, ok := cfg.ModelAliases[target]; ok && strings.TrimSpace(aliased) != "" {
			target = strings.TrimSpace(aliased)
			fromAlias = true
		}
	} else {
		fromDefault = true
		target = strings.TrimSpace(cfg.DefaultModel)
		if target == "" {
			target = strings.TrimSpace(catalog.DefaultBaseModelID)
		}
		if target == "" {
			target = strings.TrimSpace(catalog.DefaultModelID)
		}
	}

	// If catalog has no model metadata at all, pass through safely.
	if len(catalog.BaseSpecs) == 0 && len(catalog.AvailableModels) == 0 {
		return routedModelTarget{
			Mode:            mode,
			BaseModelID:     target,
			UpstreamModelID: target,
			ResolvedEffort:  effort,
		}, nil
	}

	if target == "" {
		return routedModelTarget{}, &routeError{
			Status:  http.StatusBadRequest,
			Code:    "missing_model",
			Message: "model is required; call GET /v1/models for available base models",
		}
	}

	// Strictly reject direct client requests to thinking-level variant model IDs.
	if !fromAlias && !fromDefault {
		if ref, isVariant := catalog.VariantToBase[target]; isVariant {
			return routedModelTarget{}, &routeError{
				Status: http.StatusBadRequest,
				Code:   "variant_model_not_exposed",
				Message: fmt.Sprintf(
					"model %q is a thinking-level variant and is not exposed; use base model %q with reasoning_effort=%q",
					target, ref.BaseModel, ref.Level,
				),
			}
		}
	}

	// If a configured alias or default_model points directly to a concrete variant:
	// - When client uses auto / omits effort, honor the configured variant directly.
	// - When client explicitly requests a thinking level, route strictly within its base model.
	if ref, isVariant := catalog.VariantToBase[target]; isVariant {
		if isAuto {
			return routedModelTarget{
				Mode:            mode,
				BaseModelID:     ref.BaseModel,
				UpstreamModelID: target,
				ResolvedEffort:  ref.Level,
				UsedAuto:        true,
			}, nil
		}
		target = ref.BaseModel
	}

	spec, ok := catalog.BaseSpecs[target]
	if !ok {
		return routedModelTarget{}, &routeError{
			Status:  http.StatusBadRequest,
			Code:    "model_not_found",
			Message: fmt.Sprintf("unknown model %q; call GET /v1/models for available base models", target),
		}
	}

	// Case 1: Model has no thinking-level variants (e.g. orchestrator models).
	if len(spec.Variants) == 0 {
		if !isAuto {
			return routedModelTarget{}, &routeError{
				Status: http.StatusBadRequest,
				Code:   "unsupported_reasoning_effort",
				Message: fmt.Sprintf(
					"model %q does not support thinking levels (requested %q); omit reasoning_effort or use \"auto\"",
					spec.ID, effort,
				),
			}
		}
		upstreamID := spec.DirectModelID
		if upstreamID == "" {
			upstreamID = spec.ID
		}
		return routedModelTarget{
			Mode:            mode,
			BaseModelID:     spec.ID,
			UpstreamModelID: upstreamID,
			ResolvedEffort:  "",
			UsedAuto:        isAuto,
		}, nil
	}

	// Case 2: Model has thinking-level variants.
	if isAuto {
		if variantID, exists := spec.Variants[autoNormalThoughtLevel]; exists {
			return routedModelTarget{
				Mode:            mode,
				BaseModelID:     spec.ID,
				UpstreamModelID: variantID,
				ResolvedEffort:  autoNormalThoughtLevel,
				UsedAuto:        true,
			}, nil
		}
		if spec.DirectModelID != "" {
			return routedModelTarget{
				Mode:            mode,
				BaseModelID:     spec.ID,
				UpstreamModelID: spec.DirectModelID,
				ResolvedEffort:  "",
				UsedAuto:        true,
			}, nil
		}
		return routedModelTarget{}, &routeError{
			Status: http.StatusBadRequest,
			Code:   "unsupported_reasoning_effort",
			Message: fmt.Sprintf(
				"model %q has no %q normal thinking level for auto routing; explicitly specify one of: %s",
				spec.ID, autoNormalThoughtLevel, strings.Join(spec.SupportedLevels, ", "),
			),
		}
	}

	variantID, exists := spec.Variants[effort]
	if !exists {
		return routedModelTarget{}, &routeError{
			Status: http.StatusBadRequest,
			Code:   "unsupported_reasoning_effort",
			Message: fmt.Sprintf(
				"thinking level %q is not supported for model %q; supported levels: %s (or \"auto\")",
				effort, spec.ID, strings.Join(spec.SupportedLevels, ", "),
			),
		}
	}

	return routedModelTarget{
		Mode:            mode,
		BaseModelID:     spec.ID,
		UpstreamModelID: variantID,
		ResolvedEffort:  effort,
	}, nil
}
