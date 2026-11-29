package compaction

import (
	"github.com/Autumn-27/norma/llm"
)

// The estimator is content-aware. A flat chars/4 heuristic (with count's 4/3
// scale, effectively chars/3) over-estimates prose-heavy agent transcripts by
// 30-60% — real prose runs 4-5 bytes/token — so compaction engaged early and
// burned summarizer calls. But dense payloads (base64 blobs, minified
// JSON/HTML) genuinely run ~3-3.7 bytes/token, where chars/3 is already tight.
//
// textTokens therefore splits each string into two classes and prices each at
// its own bytes-per-token rate:
//
//   - DENSE: base64/hex/hash blob runs and longer structural regions (JSON,
//     minified code, markup) whose bytes are mostly non-letter. Priced at
//     denseCharsPerToken — the same effective rate the old flat estimator
//     produced, so dense content is NEVER estimated lower than before.
//   - PROSE: everything else. Priced at proseCharsPerToken, matching the real
//     4-5 bytes/token of natural text, so the accuracy win lands exactly where
//     the old heuristic was worst.
//
// count() no longer applies the flat 4/3 scale: the per-class pricing already
// carries the conservatism (a reactive 413 + AutoCompact retry remains the
// backstop if a model tokenizes denser than assumed).
const (
	// denseAlnumRun is the [0-9A-Za-z+/=] run length at which an uninterrupted
	// run is treated as a blob (base64, hex, hashes, opaque ids). Prose words
	// and camelCase identifiers never approach this.
	denseAlnumRun = 32
	// denseRegionMin is the minimum region size for the structural test below
	// to apply; shorter spans stay prose. JSON tool_use inputs (`{"a":1}` and
	// similar scaffolding) start at ~12 bytes, and pricing their punctuation
	// dense is the conservative direction.
	denseRegionMin = 12
	// denseMaxWordRun is the ASCII-letter run length that marks a real prose
	// word and ends a dense candidate region. English words exceed 16 letters
	// only rarely; JSON keys, code identifiers and markup words never do, so a
	// 15-letter camelCase key must not split a dense region apart.
	denseMaxWordRun = 16
	// denseNonLetterPct is the share of non-ASCII-letter bytes (digits,
	// punctuation, whitespace, UTF-8 multibyte) a region must reach to count
	// as dense. Natural prose sits at ~20%; minified JSON/code and markup run
	// well above 40%. Multibyte (CJK and friends) counts as non-letter, which
	// prices it at denseCharsPerToken — matching its real ~3 bytes/token.
	denseNonLetterPct = 30
	// distinctBlobChars is the distinct-character count a ≥denseAlnumRun run
	// must show to be priced as a base64-style blob. Random base64 shows ~25
	// distinct chars in a 32-char window; repeated-char padding and separators
	// show 1-2, and real tokenizers compress those runs to a fraction of even
	// the dense rate — so low-entropy runs stay at denseCharsPerToken.
	distinctBlobChars = 12

	proseCharsPerToken = 4
	// denseCharsPerToken prices structural regions. Measured o200k_base:
	// pretty JSON ~3.05 chars/token, minified HTML ~3.4 — matches the legacy
	// effective chars/3 (parity requirement for dense content).
	denseCharsPerToken = 3
	// Blob runs (base64/hex/opaque ids) run far denser: measured o200k_base on
	// random (non-repeating) content gives ~1.47 chars/token for base64,
	// ~1.75 for hex, ~1.45 for random alnum. Pricing blobTokNum per
	// blobTokDen chars (~1.43 chars/token) lands within a few percent of real
	// base64/alnum counts and over-prices hex — the safe direction. The legacy
	// chars/3 under-estimated blobs by ~50%, a latent prompt-too-long hazard.
	blobTokNum = 7
	blobTokDen = 10
)

// EstimateTokens approximates the token footprint of messages, counting each
// block by type (text, thinking text, tool_use name+input, nested tool_result
// content) and pricing text content by measured density. Mirrors claude-code
// roughTokenCountEstimation, upgraded from a flat ~4 chars/token heuristic to
// content-aware pricing (without the 4/3 scale, which count no longer applies
// either).
func EstimateTokens(msgs []llm.Message) int {
	tok := 0
	for _, m := range msgs {
		for _, b := range m.Content {
			tok += blockTokens(b)
		}
	}
	return tok
}

// blockTokens is the per-block token estimate. A Norma ContentBlock has no
// image/document type; if one is added, its fixed 2000-token cost (claude-code
// IMAGE_MAX_TOKEN_SIZE) would be added here.
func blockTokens(b llm.ContentBlock) int {
	switch b.Type {
	case llm.BlockText:
		return textTokens(b.Text)
	case llm.BlockThinking:
		return textTokens(b.Thinking)
	case llm.BlockToolUse:
		return textTokens(b.Name) + textTokens(b.Input)
	case llm.BlockToolResult:
		n := 0
		for _, cb := range b.Content {
			n += blockTokens(cb)
		}
		return n
	default:
		return textTokens(b.Text)
	}
}

// isBlobChar reports whether c participates in base64-style blob runs.
func isBlobChar(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c == '+' || c == '/' || c == '='
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// textTokens estimates tokens of one string by partitioning it into dense
// spans and prose, then pricing each span at its class rate. Dense spans are
// (a) uninterrupted blob-char runs of denseAlnumRun+ (base64/hex/hash blobs),
// and (b) regions of denseRegionMin+ bytes with no letter run longer than
// denseMaxWordRun and a non-letter share of denseNonLetterPct+ (minified
// JSON/code, markup). Everything else is prose. Generic over string/[]byte so
// tool_use inputs are scanned without a copying conversion. Single pass: the
// per-region letter count is maintained incrementally, so each byte is
// visited once.
func textTokens[S string | ~[]byte](s S) int {
	tok := 0
	regionStart, regionLetters := 0, 0
	i, n := 0, len(s)
	for i < n {
		c := s[i]
		if isBlobChar(c) {
			j := i
			for j < n && isBlobChar(s[j]) {
				j++
			}
			if j-i >= denseAlnumRun {
				// Blob: resolve what preceded it, then price the run. Only
				// high-entropy runs get blob pricing; low-entropy runs
				// (repeated padding/separators) tokenize far cheaper and stay
				// at the legacy dense rate.
				tok += regionTokens(i-regionStart, regionLetters)
				tok += blobTokens(s[i:j])
				regionStart, regionLetters = j, 0
			} else {
				// Short run (a word or identifier): letters count toward the
				// region's letter share; a long letter subrun is a prose word
				// and ends the region.
				for k := i; k < j; {
					if !isASCIILetter(s[k]) {
						k++
						continue
					}
					l := k
					for l < j && isASCIILetter(s[l]) {
						l++
					}
					if l-k > denseMaxWordRun {
						tok += regionTokens(k-regionStart, regionLetters)
						tok += (l - k) / proseCharsPerToken
						regionStart, regionLetters = l, 0
					} else {
						regionLetters += l - k
					}
					k = l
				}
			}
			i = j
			continue
		}
		// Digits, punctuation, whitespace and multibyte bytes all belong to
		// the candidate region as non-letter content. Multibyte runes are
		// walked per byte: splitting them never changes the byte-based
		// pricing, and every byte counts as non-letter regardless.
		i++
	}
	tok += regionTokens(n-regionStart, regionLetters)
	return tok
}

// regionTokens resolves an undecided region of size bytes containing letter
// ASCII letters to tokens.
func regionTokens(size, letters int) int {
	if size <= 0 {
		return 0
	}
	if size >= denseRegionMin && (size-letters)*100/size >= denseNonLetterPct {
		return size / denseCharsPerToken
	}
	return size / proseCharsPerToken
}

// blobTokens prices a ≥denseAlnumRun blob run. High-entropy runs (enough
// distinct chars) are base64-style encodings priced at the measured
// blobTokNum/blobTokDen chars-per-token; low-entropy runs (repeated padding,
// separators) compress to far fewer real tokens and stay at denseCharsPerToken.
func blobTokens[S string | ~[]byte](run S) int {
	var seen [128]bool
	distinct := 0
	for i := 0; i < len(run); i++ {
		if c := run[i]; c < 128 && !seen[c] {
			seen[c] = true
			if distinct++; distinct >= distinctBlobChars {
				return len(run) * blobTokNum / blobTokDen
			}
		}
	}
	return len(run) / denseCharsPerToken
}
