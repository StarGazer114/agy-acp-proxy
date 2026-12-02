package bridge

import (
	"strings"
	"testing"
	"unicode/utf8"

	"agy_acp/internal/acp"
)

func TestChunkPromptBlocksPassthrough(t *testing.T) {
	blocks := []acp.PromptBlock{{Type: "text", Text: "short hello"}}

	resDisabled := ChunkPromptBlocks(blocks, 0)
	if len(resDisabled) != 1 || resDisabled[0][0].Text != "short hello" {
		t.Fatalf("expected single unchanged chunk when maxBytes=0, got %+v", resDisabled)
	}

	resUnder := ChunkPromptBlocks(blocks, 153600)
	if len(resUnder) != 1 || resUnder[0][0].Text != "short hello" {
		t.Fatalf("expected single unchanged chunk when under limit, got %+v", resUnder)
	}
}

func TestChunkPromptBlocksChineseUTF8ZeroLoss(t *testing.T) {
	// Build a ~12KB multi-byte Chinese novel string with paragraphs.
	para := strings.Repeat("林安禾顺着红枫林里的青石台阶一路小跑，树叶沙沙作响。", 12) + "\n\n"
	original := strings.Repeat(para, 12)
	if len(original) < 10000 {
		t.Fatalf("expected >10KB test text, got %d", len(original))
	}

	maxBytes := 4096
	blocks := []acp.PromptBlock{{Type: "text", Text: original}}
	chunks := ChunkPromptBlocks(blocks, maxBytes)
	if len(chunks) < 3 {
		t.Fatalf("expected >= 3 chunks for %d bytes at maxBytes=%d, got %d", len(original), maxBytes, len(chunks))
	}

	var reassembled strings.Builder
	for i, ch := range chunks {
		if totalBytes := PromptTextBytes(ch); totalBytes > maxBytes {
			t.Fatalf("chunk %d exceeded maxBytes=%d: got %d", i, maxBytes, totalBytes)
		}
		if len(ch) != 1 || ch[0].Type != "text" {
			t.Fatalf("chunk %d expected 1 text block, got %+v", i, ch)
		}
		txt := ch[0].Text
		if !utf8.ValidString(txt) {
			t.Fatalf("chunk %d has invalid UTF-8 split", i)
		}

		// Strip wrapper header up to the first "\n\n" boundary added by the wrapper.
		marker := "\n\n"
		if i < len(chunks)-1 {
			if !strings.Contains(txt, "Ingestion Only") {
				t.Fatalf("intermediate chunk %d missing Ingestion Only marker: %q", i, txt[:minInt(len(txt), 120)])
			}
		} else {
			if !strings.Contains(txt, "Final Part") {
				t.Fatalf("final chunk missing Final Part marker: %q", txt[:minInt(len(txt), 120)])
			}
		}
		idx := strings.Index(txt, marker)
		if idx < 0 {
			t.Fatalf("chunk %d missing header separator", i)
		}
		reassembled.WriteString(txt[idx+len(marker):])
	}

	if reassembled.String() != original {
		t.Fatalf("reassembled payload mismatch: got len=%d want len=%d", len(reassembled.String()), len(original))
	}
}

func TestChunkPromptBlocksPreservesImagesAndLargeSingleLineUTF8(t *testing.T) {
	// Single continuous 3-byte Chinese string without spaces or newlines (tests rune boundary safety).
	continuous := strings.Repeat("测", 3500) // 10,500 bytes
	blocks := []acp.PromptBlock{
		{Type: "image", MimeType: "image/png", Data: "iVBORw0KGgoAAAANSUhEUg=="},
		{Type: "text", Text: continuous},
	}

	maxBytes := 4096
	chunks := ChunkPromptBlocks(blocks, maxBytes)
	if len(chunks) < 3 {
		t.Fatalf("expected >= 3 chunks, got %d", len(chunks))
	}

	sawImage := false
	var reconstructed strings.Builder
	for i, ch := range chunks {
		if PromptTextBytes(ch) > maxBytes {
			t.Fatalf("chunk %d exceeded maxBytes=%d: %d", i, maxBytes, PromptTextBytes(ch))
		}
		for _, b := range ch {
			if b.Type == "image" {
				sawImage = true
				continue
			}
			if !utf8.ValidString(b.Text) {
				t.Fatalf("invalid UTF-8 in chunk %d", i)
			}
			if idx := strings.Index(b.Text, "\n\n"); idx >= 0 && (strings.Contains(b.Text[:idx], "Ingestion Only") || strings.Contains(b.Text[:idx], "Final Part")) {
				reconstructed.WriteString(b.Text[idx+2:])
			} else {
				reconstructed.WriteString(b.Text)
			}
		}
	}

	if !sawImage {
		t.Fatalf("expected image block to be preserved")
	}
	if reconstructed.String() != continuous {
		t.Fatalf("continuous UTF-8 mismatch: got %d bytes want %d bytes", len(reconstructed.String()), len(continuous))
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
