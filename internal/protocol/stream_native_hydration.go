package protocol

import (
	"bytes"
	"cmp"
	"io"
	"slices"
)

type streamTextKey struct{ item, part int64 }

type nativeTextTail struct {
	value            string
	itemID           string
	index, partIndex any
}

// Native hydration preserves original frames unless their text (or Responses
// sequence after an inserted delta) changes. Only proper marker prefixes wait.
type nativeStreamHydrator struct {
	protocol Protocol
	dst      io.Writer
	restore  func(string) string
	tails    map[streamTextKey]nativeTextTail
	metadata object
	offset   int64
	nextSeq  int64
	changed  bool
}

func (h *nativeStreamHydrator) delta(key streamTextKey, field object, name string, meta nativeTextTail) {
	original, ok := field[name].(string)
	if !ok || original == "" {
		return
	}
	value, tail := hydrateStreamText(h.restore, h.tails[key].value, original, false)
	if tail == "" {
		delete(h.tails, key)
	} else {
		meta.value = tail
		h.tails[key] = meta
	}
	if value != original {
		h.changed = true
		field[name] = value
	}
}

func (h *nativeStreamHydrator) complete(field object, name string) {
	if original, ok := field[name].(string); ok {
		if value, _ := hydrateStreamText(h.restore, "", original, true); value != original {
			h.changed = true
			field[name] = value
		}
	}
}

func (h *nativeStreamHydrator) snapshot(item object) {
	if item["type"] == "message" {
		for _, entry := range array(item["content"]) {
			part := obj(entry)
			if part["type"] == "output_text" {
				h.complete(part, "text")
			}
		}
	}
}

func (h *nativeStreamHydrator) flush(key streamTextKey) error {
	tail, ok := h.tails[key]
	if !ok {
		return nil
	}
	delete(h.tails, key)
	var event string
	data := object{}
	switch h.protocol {
	case OpenAIChat:
		for k, v := range h.metadata {
			data[k] = v
		}
		data["choices"] = []any{object{"index": key.item, "delta": object{"content": tail.value}, "finish_reason": nil}}
	case OpenAIResponses:
		event = "response.output_text.delta"
		data = object{"type": event, "output_index": tail.index, "content_index": tail.partIndex, "delta": tail.value, "sequence_number": h.nextSeq}
		if tail.itemID != "" {
			data["item_id"] = tail.itemID
		}
		h.nextSeq++
		h.offset++
	case AnthropicMessages:
		event = "content_block_delta"
		data = object{"type": event, "index": key.item, "delta": object{"type": "text_delta", "text": tail.value}}
	}
	prefix := ""
	if event != "" {
		prefix = "event: " + event + "\n"
	}
	return writeAndFlush(h.dst, []byte(prefix+"data: "+jsonString(data)+"\n\n"))
}

func (h *nativeStreamHydrator) flushMatching(item *int64) error {
	keys := make([]streamTextKey, 0, len(h.tails))
	for key := range h.tails {
		if item == nil || *item == key.item {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b streamTextKey) int {
		if a.item != b.item {
			return cmp.Compare(a.item, b.item)
		}
		return cmp.Compare(a.part, b.part)
	})
	if h.protocol == Gemini {
		for len(keys) != 0 {
			end := 1
			for end < len(keys) && keys[end].item == keys[0].item {
				end++
			}
			if err := h.flushGemini(keys[:end]); err != nil {
				return err
			}
			keys = keys[end:]
		}
		return nil
	}
	for _, key := range keys {
		if err := h.flush(key); err != nil {
			return err
		}
	}
	return nil
}

func (h *nativeStreamHydrator) flushGemini(keys []streamTextKey) error {
	data := object{}
	for k, v := range h.metadata {
		data[k] = v
	}
	parts := make([]any, keys[len(keys)-1].part+1)
	empty := object{"text": ""}
	for i := range parts {
		parts[i] = empty
	}
	for _, key := range keys {
		parts[key.part] = object{"text": h.tails[key].value}
		delete(h.tails, key)
	}
	data["candidates"] = []any{object{"index": keys[0].item, "content": object{"role": "model", "parts": parts}}}
	return writeAndFlush(h.dst, []byte("data: "+jsonString(data)+"\n\n"))
}

func (h *nativeStreamHydrator) transform(event string, data object) error {
	switch h.protocol {
	case OpenAIChat:
		for _, key := range []string{"id", "object", "created", "model", "system_fingerprint", "service_tier"} {
			put(h.metadata, key, data[key])
		}
		for _, entry := range array(data["choices"]) {
			choice := obj(entry)
			key := streamTextKey{item: number(choice["index"])}
			delta := obj(choice["delta"])
			h.delta(key, delta, "content", nativeTextTail{})
			if text(choice["finish_reason"]) != "" {
				if value, ok := delta["content"].(string); ok && h.tails[key].value != "" {
					delta["content"] = value + h.tails[key].value
					h.changed = true
					delete(h.tails, key)
				}
				if err := h.flush(key); err != nil {
					return err
				}
			}
		}
	case Gemini:
		for _, key := range []string{"responseId", "modelVersion", "createTime"} {
			put(h.metadata, key, data[key])
		}
		for _, entry := range array(data["candidates"]) {
			choice := obj(entry)
			item := number(choice["index"])
			finished := text(choice["finishReason"]) != ""
			for i, entry := range array(obj(choice["content"])["parts"]) {
				part := obj(entry)
				key := streamTextKey{item: item, part: int64(i)}
				if flag(part["thought"]) {
					continue
				}
				h.delta(key, part, "text", nativeTextTail{})
				if value, ok := part["text"].(string); finished && ok && h.tails[key].value != "" {
					part["text"] = value + h.tails[key].value
					h.changed = true
					delete(h.tails, key)
				}
			}
			if finished {
				if err := h.flushMatching(&item); err != nil {
					return err
				}
			}
		}
		if obj(data["promptFeedback"])["blockReason"] != nil {
			return h.flushMatching(nil)
		}
	case AnthropicMessages:
		key := streamTextKey{item: number(data["index"])}
		switch event {
		case "content_block_start":
			block := obj(data["content_block"])
			if block["type"] == "text" {
				h.delta(key, block, "text", nativeTextTail{})
			}
		case "content_block_delta":
			delta := obj(data["delta"])
			if delta["type"] == "text_delta" {
				h.delta(key, delta, "text", nativeTextTail{})
			}
		case "content_block_stop":
			return h.flush(key)
		case "message_stop":
			return h.flushMatching(nil)
		case "message_delta":
			if text(obj(data["delta"])["stop_reason"]) != "" {
				return h.flushMatching(nil)
			}
		}
	case OpenAIResponses:
		return h.transformResponses(event, data)
	}
	return nil
}

func (h *nativeStreamHydrator) transformResponses(event string, data object) error {
	key := streamTextKey{number(data["output_index"]), number(data["content_index"])}
	meta := nativeTextTail{itemID: text(data["item_id"]), index: data["output_index"], partIndex: data["content_index"]}
	switch event {
	case "response.output_text.delta":
		h.delta(key, data, "delta", meta)
	case "response.output_text.done":
		h.complete(data, "text")
		return h.flush(key)
	case "response.content_part.added", "response.content_part.done":
		part := obj(data["part"])
		if part["type"] == "output_text" {
			if event == "response.content_part.added" {
				h.delta(key, part, "text", meta)
			} else {
				h.complete(part, "text")
				return h.flush(key)
			}
		}
	case "response.output_item.added", "response.output_item.done":
		h.snapshot(obj(data["item"]))
		if event == "response.output_item.done" {
			return h.flushMatching(&key.item)
		}
	case "response.completed", "response.incomplete":
		for _, entry := range array(obj(data["response"])["output"]) {
			h.snapshot(obj(entry))
		}
		return h.flushMatching(nil)
	}
	return nil
}

func (h *nativeStreamHydrator) write(frame sseFrame, data object, done bool) error {
	if done {
		if err := h.flushMatching(nil); err != nil {
			return err
		}
	}
	if data != nil {
		h.changed = false
		seq, hasSeq := tokenCount(data["sequence_number"])
		if h.protocol == OpenAIResponses && hasSeq {
			h.nextSeq = seq + h.offset
		}
		if err := h.transform(nonempty(text(data["type"]), frame.event), data); err != nil {
			return err
		}
		if h.protocol == OpenAIResponses && hasSeq {
			if h.offset != 0 {
				data["sequence_number"] = seq + h.offset
				h.changed = true
			}
			h.nextSeq = seq + h.offset + 1
		}
		if h.changed {
			frame.raw = replaceSSEData(frame.raw, jsonString(data))
		}
	}
	return writeAndFlush(h.dst, frame.raw)
}

// Preserve non-data SSE fields and line endings when replacing JSON.
func replaceSSEData(raw []byte, data string) []byte {
	var out bytes.Buffer
	wroteData := false
	for len(raw) != 0 {
		line, rest, hasNewline := bytes.Cut(raw, []byte("\n"))
		raw = rest
		name, _, _ := bytes.Cut(bytes.TrimSuffix(line, []byte("\r")), []byte(":"))
		if string(name) == "data" {
			if wroteData {
				continue
			}
			out.WriteString("data: ")
			out.WriteString(data)
			if bytes.HasSuffix(line, []byte("\r")) {
				out.WriteByte('\r')
			}
			wroteData = true
		} else {
			out.Write(line)
		}
		if hasNewline {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}
