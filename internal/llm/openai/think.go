package openai

import "strings"

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

// thinkSplitter routes a leading <think>…</think> block of streamed content
// to reasoning. Servers that already separate reasoning (reasoning_content)
// never trigger it; it protects the answer from models whose template leaks
// the block into the content. Tags split across chunks are handled.
type thinkSplitter struct {
	state int // 0 undecided, 1 inside the think block, 2 plain content
	buf   strings.Builder
}

// push consumes a chunk and returns what is now known to be reasoning and
// content.
func (s *thinkSplitter) push(chunk string) (reasoning, content string) {
	switch s.state {
	case 2:
		return "", chunk
	case 0:
		s.buf.WriteString(chunk)
		pending := s.buf.String()
		trimmed := strings.TrimLeft(pending, " \t\r\n")
		switch {
		case trimmed == "" || (len(trimmed) < len(thinkOpen) && strings.HasPrefix(thinkOpen, trimmed)):
			return "", "" // cannot decide yet
		case strings.HasPrefix(trimmed, thinkOpen):
			s.state = 1
			s.buf.Reset()
			return s.push(strings.TrimPrefix(trimmed, thinkOpen))
		default:
			s.state = 2
			s.buf.Reset()
			return "", pending
		}
	default: // inside the think block
		s.buf.WriteString(chunk)
		pending := s.buf.String()
		if index := strings.Index(pending, thinkClose); index >= 0 {
			s.state = 2
			s.buf.Reset()
			return pending[:index], strings.TrimLeft(pending[index+len(thinkClose):], " \t\r\n")
		}
		// Keep a tail that could be the start of "</think>".
		keep := 0
		for n := len(thinkClose) - 1; n > 0; n-- {
			if strings.HasSuffix(pending, thinkClose[:n]) {
				keep = n
				break
			}
		}
		s.buf.Reset()
		s.buf.WriteString(pending[len(pending)-keep:])
		return pending[:len(pending)-keep], ""
	}
}

// flush returns whatever is still buffered at the end of the stream.
func (s *thinkSplitter) flush() (reasoning, content string) {
	pending := s.buf.String()
	s.buf.Reset()
	if s.state == 1 {
		return pending, ""
	}
	return "", pending
}
