package bridge

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"agy_acp/internal/acp"
)

const wrapperReserveBytes = 512

// PromptTextBytes returns the total UTF-8 byte length across all text blocks.
func PromptTextBytes(blocks []acp.PromptBlock) int {
	total := 0
	for _, b := range blocks {
		if b.Type == "text" {
			total += len(b.Text)
		}
	}
	return total
}

// ChunkPromptBlocks splits oversized prompt text blocks into multiple sequential ACP
// `session/prompt` turns so each turn stays safely below agy's ~192 KB per-USER_INPUT truncation limit.
// Normal requests at or below maxBytes (or when maxBytes <= 0) are returned unchanged as a single turn.
func ChunkPromptBlocks(blocks []acp.PromptBlock, maxBytes int) [][]acp.PromptBlock {
	if len(blocks) == 0 || maxBytes <= 0 || PromptTextBytes(blocks) <= maxBytes {
		return [][]acp.PromptBlock{blocks}
	}

	payloadLimit := maxBytes - wrapperReserveBytes
	if maxBytes <= 2048 {
		payloadLimit = maxBytes / 2
		if payloadLimit < 1 {
			payloadLimit = 1
		}
	} else if payloadLimit < 2048 {
		payloadLimit = 2048
	}

	var rawChunks [][]acp.PromptBlock
	var curChunk []acp.PromptBlock
	curTextBytes := 0

	flushChunk := func() {
		if len(curChunk) > 0 {
			rawChunks = append(rawChunks, curChunk)
			curChunk = nil
			curTextBytes = 0
		}
	}

	appendTextBlock := func(txt string) {
		if txt == "" {
			return
		}
		if len(curChunk) > 0 && curChunk[len(curChunk)-1].Type == "text" {
			curChunk[len(curChunk)-1].Text += txt
		} else {
			curChunk = append(curChunk, acp.PromptBlock{Type: "text", Text: txt})
		}
		curTextBytes += len(txt)
	}

	for _, b := range blocks {
		if b.Type != "text" {
			curChunk = append(curChunk, b)
			continue
		}
		rem := b.Text
		if rem == "" {
			continue
		}
		for len(rem) > 0 {
			avail := payloadLimit - curTextBytes
			if len(rem) <= avail {
				appendTextBlock(rem)
				rem = ""
				break
			}
			// If the current chunk already holds a meaningful amount of data and cannot fit
			// a single UTF-8 segment cleanly, flush first so the next segment gets full budget.
			if curTextBytes > 0 && avail < payloadLimit/4 {
				flushChunk()
				continue
			}
			cut := findUTF8SplitOffset(rem, avail)
			if cut <= 0 {
				flushChunk()
				continue
			}
			appendTextBlock(rem[:cut])
			rem = rem[cut:]
			if len(rem) > 0 {
				flushChunk()
			}
		}
	}
	flushChunk()

	if len(rawChunks) <= 1 {
		return [][]acp.PromptBlock{blocks}
	}

	total := len(rawChunks)
	out := make([][]acp.PromptBlock, total)
	for i, chunk := range rawChunks {
		var prefix string
		if i < total-1 {
			prefix = fmt.Sprintf(
				"[Context Part %d/%d — Ingestion Only]\n"+
					"The conversation input is split into %d parts to avoid single-turn truncation.\n"+
					"Do NOT answer, summarize, or call tools yet. Reply ONLY with \"OK\" to acknowledge part %d/%d.\n\n",
				i+1, total, total, i+1, total,
			)
		} else {
			prefix = fmt.Sprintf(
				"[Context Part %d/%d — Final Part]\n"+
					"All %d parts have now been provided. Respond normally to the full conversation context and the final user request below.\n\n",
				i+1, total, total,
			)
		}
		out[i] = prependTextToChunk(chunk, prefix)
	}
	return out
}

func prependTextToChunk(chunk []acp.PromptBlock, prefix string) []acp.PromptBlock {
	copied := make([]acp.PromptBlock, len(chunk))
	copy(copied, chunk)
	for i := range copied {
		if copied[i].Type == "text" {
			copied[i].Text = prefix + copied[i].Text
			return copied
		}
	}
	return append([]acp.PromptBlock{{Type: "text", Text: strings.TrimSpace(prefix)}}, copied...)
}

// findUTF8SplitOffset returns a safe byte offset <= limit aligned to a UTF-8 rune boundary,
// preferring paragraph, newline, space, or CJK sentence punctuation breaks in [limit/2, limit].
func findUTF8SplitOffset(s string, limit int) int {
	if limit <= 0 || len(s) == 0 {
		return 0
	}
	if len(s) <= limit {
		return len(s)
	}

	// Walk back to a valid UTF-8 rune start at or below limit.
	safeEnd := limit
	for safeEnd > 0 && !utf8.RuneStart(s[safeEnd]) {
		safeEnd--
	}
	if safeEnd == 0 {
		_, size := utf8.DecodeRuneInString(s)
		if size <= 0 {
			return 1
		}
		return size
	}

	minSearch := safeEnd / 2
	sub := s[:safeEnd]

	// 1. Prefer double-newline paragraph break.
	if idx := strings.LastIndex(sub, "\n\n"); idx >= minSearch && idx+2 <= safeEnd {
		return idx + 2
	}
	// 2. Prefer single newline.
	if idx := strings.LastIndexByte(sub, '\n'); idx >= minSearch && idx+1 <= safeEnd {
		return idx + 1
	}
	// 3. Prefer whitespace or CJK sentence punctuation.
	bestPunct := -1
	for _, sep := range []string{"。", "！", "？", "；", ". ", " "} {
		if idx := strings.LastIndex(sub, sep); idx >= minSearch {
			end := idx + len(sep)
			if end <= safeEnd && end > bestPunct {
				bestPunct = end
			}
		}
	}
	if bestPunct > 0 {
		return bestPunct
	}

	return safeEnd
}
