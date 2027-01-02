package server

import (
	"sort"
	"strings"
	"unicode"
)

// Scoring weights for the Gotoh affine-gap (fzf-v2-style) fuzzy path matcher.
// Boundary bonuses inherit across consecutive characters; basename position
// bonuses apply per rune so basename matches win without splitting words at '/'.
const (
	fuzzyScoreMatch             = 16
	fuzzyScoreGapStart          = -6
	fuzzyScoreGapExtension      = -1
	fuzzyBonusBoundarySlash     = 9
	fuzzyBonusBoundary          = 8
	fuzzyBonusBoundaryDot       = 6
	fuzzyBonusCamel123          = 7
	fuzzyBonusConsecutive       = 7
	fuzzyBonusFirstCharMult     = 2
	fuzzyBonusBasenameChar      = 2
	fuzzyBonusBasenameStart     = 4
	fuzzyBonusExactBasename     = 12
	fuzzyBonusExactBasenameStem = 12
	fuzzyMaxDPCells             = 200000
	fuzzyNegInf                 = -1 << 29
)

// fuzzyMatch is one ranked path plus the rune offsets that matched.
type fuzzyMatch struct {
	str            string
	matchedIndexes []int
	score          int
}

const (
	fuzzyClassOther uint8 = iota
	fuzzyClassLower
	fuzzyClassUpper
	fuzzyClassDigit
)

func classifyFuzzyRune(r rune) uint8 {
	if r < 128 {
		switch {
		case r >= 'a' && r <= 'z':
			return fuzzyClassLower
		case r >= 'A' && r <= 'Z':
			return fuzzyClassUpper
		case r >= '0' && r <= '9':
			return fuzzyClassDigit
		}
		return fuzzyClassOther
	}
	switch {
	case unicode.IsLower(r):
		return fuzzyClassLower
	case unicode.IsUpper(r):
		return fuzzyClassUpper
	case unicode.IsDigit(r):
		return fuzzyClassDigit
	}
	return fuzzyClassOther
}

func foldFuzzyRune(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	if r < 128 {
		return r
	}
	return unicode.ToLower(r)
}

func fuzzyBoundaryBonus(prev rune) int {
	switch prev {
	case '/':
		return fuzzyBonusBoundarySlash
	case '-', '_', ' ', '\\', ':', ',':
		return fuzzyBonusBoundary
	case '.':
		return fuzzyBonusBoundaryDot
	}
	return 0
}

func growSlice[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}

type fuzzyPattern struct {
	folded []rune
	ascii  bool
}

func compileFuzzyPattern(term string) fuzzyPattern {
	folded := make([]rune, 0, len(term))
	ascii := true
	for _, r := range term {
		f := foldFuzzyRune(r)
		folded = append(folded, f)
		ascii = ascii && f < 128
	}
	return fuzzyPattern{folded: folded, ascii: ascii}
}

// fuzzySubseqMatch reports whether pat appears case-insensitively as a
// subsequence of text. Scanning raw bytes for ASCII patterns is UTF-8 safe
// because all multi-byte UTF-8 bytes are >= 0x80.
func fuzzySubseqMatch(pat fuzzyPattern, text string) bool {
	plen := len(pat.folded)
	if plen == 0 {
		return true
	}
	pi := 0
	if pat.ascii {
		for i := 0; i < len(text); i++ {
			if lowerASCII(text[i]) == byte(pat.folded[pi]) {
				if pi++; pi == plen {
					return true
				}
			}
		}
		return false
	}
	for _, r := range text {
		if foldFuzzyRune(r) == pat.folded[pi] {
			if pi++; pi == plen {
				return true
			}
		}
	}
	return false
}

// fuzzyScratch reuses per-candidate buffers across a search so scoring
// thousands of paths only allocates winning highlight slices.
type fuzzyScratch struct {
	runes, folded        []rune
	boundBonus, posBonus []int
	prevM, currM         []int
	prevRB, currRB       []int
	prevJ                []int32
	baseStart, baseEnd   int
}

// prepare decodes text once per matching candidate and precomputes boundary
// and basename bonuses shared across all terms of a multi-term query.
func (sc *fuzzyScratch) prepare(text string) {
	sc.runes = sc.runes[:0]
	for _, r := range text {
		sc.runes = append(sc.runes, r)
	}
	n := len(sc.runes)
	sc.folded = growSlice(sc.folded, n)
	sc.boundBonus = growSlice(sc.boundBonus, n)
	sc.posBonus = growSlice(sc.posBonus, n)
	sc.prevM = growSlice(sc.prevM, n)
	sc.currM = growSlice(sc.currM, n)
	sc.prevRB = growSlice(sc.prevRB, n)
	sc.currRB = growSlice(sc.currRB, n)

	baseEnd := n
	if baseEnd > 0 && sc.runes[baseEnd-1] == '/' {
		baseEnd--
	}
	baseStart := 0
	for i := baseEnd - 1; i >= 0; i-- {
		if sc.runes[i] == '/' {
			baseStart = i + 1
			break
		}
	}
	sc.baseStart, sc.baseEnd = baseStart, baseEnd

	prevClass := fuzzyClassOther
	for j, r := range sc.runes {
		sc.folded[j] = foldFuzzyRune(r)
		curClass := classifyFuzzyRune(r)
		bb := 0
		if j == 0 {
			bb = fuzzyBonusBoundarySlash
		} else if b := fuzzyBoundaryBonus(sc.runes[j-1]); b > 0 {
			bb = b
		} else if (prevClass == fuzzyClassLower && curClass == fuzzyClassUpper) ||
			(prevClass != fuzzyClassDigit && curClass == fuzzyClassDigit) {
			bb = fuzzyBonusCamel123
		}
		sc.boundBonus[j] = bb

		pb := 0
		if j >= baseStart && j < baseEnd {
			pb = fuzzyBonusBasenameChar
			if j == baseStart {
				pb += fuzzyBonusBasenameStart
			}
		}
		sc.posBonus[j] = pb
		prevClass = curClass
	}
}

// matchTerm aligns pat against the text already prepared in sc using Gotoh
// affine-gap DP. Callers must verify fuzzySubseqMatch first.
func (sc *fuzzyScratch) matchTerm(pat []rune) (int, []int) {
	m, n := len(pat), len(sc.runes)
	if m*n > fuzzyMaxDPCells {
		idx := make([]int, 0, m)
		for j, pi := 0, 0; j < n && pi < m; j++ {
			if sc.folded[j] == pat[pi] {
				idx = append(idx, j)
				pi++
			}
		}
		return m * fuzzyScoreMatch, idx
	}

	folded, boundBonus, posBonus := sc.folded, sc.boundBonus, sc.posBonus
	prevM, currM := sc.prevM, sc.currM
	prevRB, currRB := sc.prevRB, sc.currRB
	if m > 1 {
		sc.prevJ = growSlice(sc.prevJ, m*n)
	}
	prevJ := sc.prevJ

	for j := 0; j < n; j++ {
		if folded[j] == pat[0] {
			prevM[j] = fuzzyScoreMatch + boundBonus[j]*fuzzyBonusFirstCharMult + posBonus[j]
			prevRB[j] = boundBonus[j]
			if m > 1 {
				prevJ[j] = -1
			}
		} else {
			prevM[j], prevRB[j] = fuzzyNegInf, 0
		}
	}

	for i := 1; i < m; i++ {
		row, p := i*n, pat[i]
		gapBest, gapFrom := fuzzyNegInf, int32(-1)
		for j := 0; j < n; j++ {
			currM[j], currRB[j] = fuzzyNegInf, 0
			if j >= 2 {
				if gapBest > fuzzyNegInf {
					gapBest += fuzzyScoreGapExtension
				}
				if prevM[j-2] > fuzzyNegInf {
					if cand := prevM[j-2] + fuzzyScoreGapStart; cand >= gapBest {
						gapBest, gapFrom = cand, int32(j-2)
					}
				}
			}
			if j < i || folded[j] != p {
				continue
			}

			diagScore, diagRB := fuzzyNegInf, 0
			if prevM[j-1] > fuzzyNegInf {
				diagRB = max(prevRB[j-1], boundBonus[j])
				diagScore = prevM[j-1] + fuzzyScoreMatch + max(fuzzyBonusConsecutive, diagRB) + posBonus[j]
			}
			gapScore := fuzzyNegInf
			if gapBest > fuzzyNegInf {
				gapScore = gapBest + fuzzyScoreMatch + boundBonus[j] + posBonus[j]
			}

			if diagScore >= gapScore && diagScore > fuzzyNegInf {
				currM[j], currRB[j], prevJ[row+j] = diagScore, diagRB, int32(j-1)
			} else if gapScore > fuzzyNegInf {
				currM[j], currRB[j], prevJ[row+j] = gapScore, boundBonus[j], gapFrom
			}
		}
		prevM, currM = currM, prevM
		prevRB, currRB = currRB, prevRB
	}

	bestScore, bestJ := fuzzyNegInf, -1
	for j := m - 1; j < n; j++ {
		if prevM[j] > bestScore {
			bestScore, bestJ = prevM[j], j
		}
	}

	indexes := make([]int, m)
	if m == 1 {
		indexes[0] = bestJ
	} else {
		for i, j := m-1, bestJ; i >= 0; i-- {
			indexes[i] = j
			j = int(prevJ[i*n+j])
		}
	}

	if indexes[0] == sc.baseStart && indexes[m-1] == sc.baseStart+m-1 {
		if m == sc.baseEnd-sc.baseStart {
			bestScore += fuzzyBonusExactBasename
		} else if sc.baseStart+m < sc.baseEnd && sc.runes[sc.baseStart+m] == '.' {
			bestScore += fuzzyBonusExactBasenameStem
		}
	}
	return bestScore, indexes
}

// findFuzzyMulti fuzzy-matches query against files. Whitespace splits query
// into ANDed terms matched in any order with unioned rune-offset highlights.
func findFuzzyMulti(query string, files []string) []fuzzyMatch {
	terms := dedupeFold(strings.Fields(query))
	if len(terms) == 0 {
		return nil
	}
	pats := make([]fuzzyPattern, len(terms))
	for i, t := range terms {
		pats[i] = compileFuzzyPattern(t)
	}

	var sc fuzzyScratch
	seen := make(map[string]struct{})
	var out []fuzzyMatch
	for _, p := range files {
		matched := true
		for _, pat := range pats {
			if !fuzzySubseqMatch(pat, p) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		// `git ls-files` lists a path once per stage during an unresolved
		// merge; duplicate rows would collide on the UI list's :key.
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}

		sc.prepare(p)
		totalScore := 0
		var matchedIndexes []int
		for _, pat := range pats {
			s, idx := sc.matchTerm(pat.folded)
			totalScore += s
			if len(pats) == 1 {
				matchedIndexes = idx
			} else {
				matchedIndexes = append(matchedIndexes, idx...)
			}
		}
		if len(pats) > 1 {
			matchedIndexes = dedupeSorted(matchedIndexes)
		}
		out = append(out, fuzzyMatch{str: p, matchedIndexes: matchedIndexes, score: totalScore})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		if len(out[i].str) != len(out[j].str) {
			return len(out[i].str) < len(out[j].str)
		}
		return out[i].str < out[j].str
	})
	return out
}
