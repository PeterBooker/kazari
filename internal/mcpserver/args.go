package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/mcpx"
	"github.com/PeterBooker/kazari/internal/wire"
)

var numberArgs = []string{"expected_version", "base_version", "version", "start_line", "end_line", "offset", "limit",
	"files_before", "archive_bytes", "thread", "days"}

var numberListArgs = []string{"resolves", "threads"}

// editAliases maps other tools' names for edit fields to ours.
var editAliases = map[string]string{"old_string": "old_text", "new_string": "new_text"}

var editFields = []string{"old_text", "new_text", "old_string", "new_string", "replace_all", "start", "end", "after", "before"}

// argsMiddleware forgives common model slips before the SDK validates, and turns a
// validation failure into invalid_argument stating the expected shape.
func (b *builder) argsMiddleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if method != "tools/call" || !ok {
				return next(ctx, method, req)
			}
			params.Arguments = normalizeArgs(params.Name, params.Arguments)
			res, err := next(ctx, method, req)
			if r, ok := res.(*mcp.CallToolResult); ok && r != nil && r.IsError {
				if _, ours := errors.AsType[*mcpx.ToolError](r.GetError()); !ours {
					b.schemaError(params.Name, r)
				}
			}
			return res, err
		}
	}
}

// schemaError replaces the SDK's text, which names anonymous schemas.
func (b *builder) schemaError(tool string, r *mcp.CallToolResult) {
	detail := ""
	if cause := r.GetError(); cause != nil {
		detail = cause.Error()
	}
	for _, p := range []string{`validating "arguments": `, "validating root: "} {
		detail = strings.TrimPrefix(detail, p)
	}
	msg := "the arguments do not match the input schema of " + tool
	if detail != "" && !strings.Contains(detail, "<anonymous schema>") && len(detail) <= 300 {
		msg += ": " + detail
	}
	te := &mcpx.ToolError{Err: wire.Error{Code: errcode.InvalidArgument, Message: msg}, Next: argShape(tool), Cause: r.GetError()}
	r.Content = nil
	r.SetError(te)
}

func argShape(tool string) string {
	switch tool {
	case "edit_file":
		return "Send {slug, path, edits: [{old_text, new_text}], expected_version}: edits is a list, and each edit " +
			"needs one of old_text, start, after or before, plus new_text (omitted, it deletes). Numbers are plain numbers."
	case "update_artifact":
		return "Send {slug, files: [{path, content}], expected_version}: files is a list, and each entry has content, " +
			"url, edits (as in edit_file) or delete: true. Numbers are plain numbers."
	case "create_artifact":
		return "Send {slug, name, description, files: [{path, content}]}: files is a list of objects, each with path " +
			"and content (encoding \"base64\" for binary files)."
	}
	return "Check the argument names and types against the tool's input schema, then call again."
}

// normalizeArgs fixes known slips: integers as strings, other tools' edit field names,
// edits at the top level or as one object, files as a path-to-content map. Anything
// unreadable is returned as is for the SDK to refuse. Values stay raw JSON so large
// files are never decoded or re-encoded.
func normalizeArgs(tool string, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return raw
	}
	changed := numbers(args)
	switch tool {
	case "edit_file":
		if _, has := args["edits"]; !has {
			edit := map[string]json.RawMessage{}
			for _, f := range editFields {
				if v, ok := args[f]; ok {
					edit[f] = v
					delete(args, f)
				}
			}
			if len(edit) > 0 {
				list, err := json.Marshal([]map[string]json.RawMessage{edit})
				if err != nil {
					return raw
				}
				args["edits"], changed = list, true
			}
		}
		changed = editList(args) || changed
	case "update_artifact", "create_artifact":
		changed = fileList(args) || changed
		changed = fileEdits(args) || changed
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(args)
	if err != nil {
		return raw
	}
	return out
}

// kind is the first byte of a JSON value: '{', '[', '"', a digit, '-', 't', 'f' or 'n'.
func kind(v json.RawMessage) byte {
	v = bytes.TrimLeft(v, " \t\r\n")
	if len(v) == 0 {
		return 0
	}
	return v[0]
}

func numbers(args map[string]json.RawMessage) bool {
	changed := false
	for _, k := range numberArgs {
		if n, ok := number(args[k]); ok {
			args[k], changed = n, true
		}
	}
	for _, k := range numberListArgs {
		if kind(args[k]) != '[' || !bytes.Contains(args[k], []byte{'"'}) {
			continue
		}
		var list []json.RawMessage
		if json.Unmarshal(args[k], &list) != nil {
			continue
		}
		fixed := false
		for i, v := range list {
			if n, ok := number(v); ok {
				list[i], fixed = n, true
			}
		}
		if !fixed {
			continue
		}
		if out, err := json.Marshal(list); err == nil {
			args[k], changed = out, true
		}
	}
	return changed
}

// number is the integer a JSON string holds, if v is one.
func number(v json.RawMessage) (json.RawMessage, bool) {
	if kind(v) != '"' {
		return nil, false
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return nil, false
	}
	s = strings.TrimSpace(s)
	if _, err := strconv.ParseInt(s, 10, 64); err != nil {
		return nil, false
	}
	return json.RawMessage(s), true
}

func editList(m map[string]json.RawMessage) bool {
	changed := false
	if kind(m["edits"]) == '{' {
		m["edits"], changed = append(append(json.RawMessage{'['}, m["edits"]...), ']'), true
	}
	if kind(m["edits"]) != '[' {
		return changed
	}
	var list []json.RawMessage
	if json.Unmarshal(m["edits"], &list) != nil {
		return changed
	}
	renamed := false
	for i, e := range list {
		if kind(e) != '{' {
			continue
		}
		var edit map[string]json.RawMessage
		if json.Unmarshal(e, &edit) != nil {
			continue
		}
		aliased := false
		for alias, name := range editAliases {
			if v, ok := edit[alias]; ok {
				if _, taken := edit[name]; !taken {
					edit[name] = v
				}
				delete(edit, alias)
				aliased = true
			}
		}
		if !aliased {
			continue
		}
		out, err := json.Marshal(edit)
		if err != nil {
			continue
		}
		list[i], renamed = out, true
	}
	if !renamed {
		return changed
	}
	out, err := json.Marshal(list)
	if err != nil {
		return changed
	}
	m["edits"] = out
	return true
}

func fileList(args map[string]json.RawMessage) bool {
	if kind(args["files"]) != '{' {
		return false
	}
	var files map[string]json.RawMessage
	if json.Unmarshal(args["files"], &files) != nil {
		return false
	}
	list := make([]json.RawMessage, 0, len(files))
	for _, path := range slices.Sorted(maps.Keys(files)) {
		v := files[path]
		var entry map[string]json.RawMessage
		switch kind(v) {
		case '"':
			entry = map[string]json.RawMessage{"content": v}
		case '{':
			if json.Unmarshal(v, &entry) != nil {
				return false
			}
		default:
			return false
		}
		if _, has := entry["path"]; !has {
			p, err := json.Marshal(path)
			if err != nil {
				return false
			}
			entry["path"] = p
		}
		out, err := json.Marshal(entry)
		if err != nil {
			return false
		}
		list = append(list, out)
	}
	out, err := json.Marshal(list)
	if err != nil {
		return false
	}
	args["files"] = out
	return true
}

// fileEdits applies editList; only files naming "edits" are decoded, so content-only calls are not copied.
func fileEdits(args map[string]json.RawMessage) bool {
	if kind(args["files"]) != '[' || !bytes.Contains(args["files"], []byte(`"edits"`)) {
		return false
	}
	var files []json.RawMessage
	if json.Unmarshal(args["files"], &files) != nil {
		return false
	}
	changed := false
	for i, f := range files {
		if kind(f) != '{' || !bytes.Contains(f, []byte(`"edits"`)) {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(f, &m) != nil || !editList(m) {
			continue
		}
		out, err := json.Marshal(m)
		if err != nil {
			continue
		}
		files[i], changed = out, true
	}
	if !changed {
		return false
	}
	out, err := json.Marshal(files)
	if err != nil {
		return false
	}
	args["files"] = out
	return true
}
