package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/eladser/mtop/internal/agent/js"
	"github.com/eladser/mtop/internal/chat"
)

type tool struct {
	name, desc string
	args       [][2]string // name and description, all strings, all required
}

var tools = []tool{
	{"list_files", "List every file in the project.", nil},
	{"read_file", "Read a file.", [][2]string{
		{"path", "File to read"}}},
	{"edit_file", "Replace one piece of text in a file. old_text has to match the file exactly, spaces and line breaks included, and appear only once.", [][2]string{
		{"path", "File to edit"},
		{"old_text", "Text to replace"},
		{"new_text", "Text to put in its place"}}},
	{"write_file", "Create a file, or replace everything in it.", [][2]string{
		{"path", "File to write"},
		{"content", "The whole file"}}},
	{"run_tests", "Run the project's tests and show the result.", nil},
}

func toolDefs() []chat.Tool {
	var out []chat.Tool
	for _, t := range tools {
		props, req := map[string]any{}, []string{}
		for _, a := range t.args {
			props[a[0]] = map[string]string{"type": "string", "description": a[1]}
			req = append(req, a[0])
		}
		b, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": req})
		out = append(out, chat.Tool{Name: t.name, Desc: t.desc, Params: b})
	}
	return out
}

// space is the project in memory, as the model has left it so far.
type space struct {
	task  Task
	files map[string]string
}

func newSpace(t Task) *space { return &space{t, maps.Clone(t.Files)} }

func (s *space) test() (js.Result, error) { return js.Run(s.files, s.task.Files, s.task.Test) }

func parseArgs(c chat.Call) (map[string]string, error) {
	i := slices.IndexFunc(tools, func(t tool) bool { return t.name == c.Name })
	if i < 0 {
		return nil, fmt.Errorf("there is no tool called %q", c.Name)
	}
	raw := map[string]any{}
	// some models send nothing at all when a tool takes no arguments
	if s := strings.TrimSpace(c.Args); s != "" {
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			return nil, fmt.Errorf("the arguments aren't a JSON object: %v", err)
		}
	}
	args := map[string]string{}
	for _, a := range tools[i].args {
		v, found := raw[a[0]]
		if !found {
			return nil, fmt.Errorf("%s needs %s", c.Name, a[0])
		}
		str, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s has to be a string", a[0])
		}
		args[a[0]] = str
	}
	return args, nil
}

// maxOut keeps one failed assertion on a huge value from filling the context.
const maxOut = 4000

// do carries out one call, counts it in r and returns what the model gets
// to see. An error means mtop failed, not the model.
func (s *space) do(c chat.Call, r *Run) (string, error) {
	r.Calls++
	a, err := parseArgs(c)
	if err != nil {
		return "error: " + err.Error(), nil
	}
	r.Valid++
	name := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(a["path"], "\\", "/")), "/")
	src, found := s.files[name]
	missing := fmt.Sprintf("error: there is no file %q", a["path"])

	switch c.Name {
	case "list_files":
		return strings.Join(slices.Sorted(maps.Keys(s.files)), "\n"), nil
	case "read_file":
		if !found {
			return missing, nil
		}
		r.looked = true
		return src, nil
	case "edit_file":
		r.Edits++
		old := a["old_text"]
		n := 0
		if old != "" {
			n = strings.Count(src, old)
		}
		switch {
		case !found:
			r.NoFile++
			return missing, nil
		case n == 0:
			r.NoMatch++
			return "error: old_text isn't in " + name + ". It has to match the file exactly.", nil
		case n > 1:
			r.ManyMatch++
			return fmt.Sprintf("error: old_text appears %d times in %s. Include more of the lines around it.", n, name), nil
		case old == a["new_text"]:
			r.NoChange++
			return "error: old_text and new_text are the same", nil
		}
		r.Applied++
		s.files[name] = strings.Replace(src, old, a["new_text"], 1)
		return "edited " + name, nil
	case "write_file":
		if name == "" {
			return "error: path is empty", nil
		}
		s.files[name] = a["content"]
		return "wrote " + name, nil
	default: // run_tests, parseArgs turned away the rest
		res, err := s.test()
		if err != nil {
			return "", err
		}
		r.looked = true
		if len(res.Out) > maxOut {
			res.Out = strings.ToValidUTF8(res.Out[:maxOut], "") + "\n..."
		}
		return res.Out, nil
	}
}
