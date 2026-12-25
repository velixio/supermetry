package alerts

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"text/template"
	"text/template/parse"
)

// A message template contains text, comments, {{.variable}}, {{or .variable "text"}} and
// the same with and, and if, else if, else and end with conditions. A condition is a
// variable, a comparison (eq, ne, lt, le, gt, ge) of variables and texts in quotes, or
// and, or and not of conditions. The guide lists the same.
const (
	maxTemplateNodes = 2000
	maxTemplateDepth = 100
	// maxTemplateOutput is where the execution stops. It is above every limit of a
	// message, so that the caller sees that the text is too long.
	maxTemplateOutput = 4 * MaxTemplateBodyBytes
)

var (
	errTemplateFull    = errors.New("the text of the template is too long")
	errEmptyMessage    = errors.New("the template gives no text for this alert")
	errTemplateContent = fmt.Errorf("%w: it can contain only text, variables, or and and with variables and quoted texts, and if, else and end with the conditions eq, ne, lt, le, gt, ge, and, or, not", ErrInvalidTemplate)
)

func parseTemplate(name, source string) (*template.Template, error) {
	if len(source) > MaxTemplateBodyBytes {
		return nil, errTemplateFull
	}
	parsed, err := template.New(name).Option("missingkey=error").Parse(source)
	if err != nil {
		return nil, err
	}
	if len(parsed.Templates()) > 1 || parsed.Tree == nil {
		return nil, errTemplateContent
	}
	check := templateCheck{}
	if !check.list(parsed.Root, 0) {
		return nil, errTemplateContent
	}
	return parsed, nil
}

// executeTemplate fills in a template. A result over maxTemplateOutput is cut.
func executeTemplate(name, source string, values map[string]string) (string, error) {
	parsed, err := parseTemplate(name, source)
	if err != nil {
		return "", err
	}
	var output limitedBuffer
	if err := parsed.Execute(&output, values); err != nil && !errors.Is(err, errTemplateFull) {
		return "", err
	}
	return output.String(), nil
}

// limitedBuffer keeps the first maxTemplateOutput bytes and then fails.
type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if free := maxTemplateOutput - b.Len(); len(p) > free {
		n, _ := b.Buffer.Write(p[:free])
		return n, errTemplateFull
	}
	return b.Buffer.Write(p)
}

type templateCheck struct{ nodes int }

// enter counts a node and says if the template may still have it.
func (c *templateCheck) enter(depth int) bool {
	c.nodes++
	return c.nodes <= maxTemplateNodes && depth <= maxTemplateDepth
}

func (c *templateCheck) list(list *parse.ListNode, depth int) bool {
	if list == nil {
		return true
	}
	for _, node := range list.Nodes {
		if !c.enter(depth) {
			return false
		}
		switch node := node.(type) {
		case *parse.TextNode, *parse.CommentNode:
		case *parse.ActionNode:
			command := onlyCommand(node.Pipe)
			if command == nil || !c.value(command, depth) {
				return false
			}
		case *parse.IfNode:
			if !c.condition(node.Pipe, depth+1) || !c.list(node.List, depth+1) || !c.list(node.ElseList, depth+1) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// value checks what is written into the message: a variable, or the function or or and
// of variables and quoted texts, which gives back one of them.
func (c *templateCheck) value(command *parse.CommandNode, depth int) bool {
	function, ok := command.Args[0].(*parse.IdentifierNode)
	if !ok {
		return len(command.Args) == 1 && isTemplateVariable(command.Args[0])
	}
	if function.Ident != "or" && function.Ident != "and" || len(command.Args) == 1 {
		return false
	}
	for _, arg := range command.Args[1:] {
		// A quoted text can have control characters that the source does not show.
		text, quoted := arg.(*parse.StringNode)
		if !c.enter(depth) || !(quoted && !containsUnsafeControl(text.Text) || isTemplateVariable(arg)) {
			return false
		}
	}
	return true
}

// condition checks a condition: a variable, a pipe with parentheses around one, or a
// function of the list above.
func (c *templateCheck) condition(node parse.Node, depth int) bool {
	if !c.enter(depth) {
		return false
	}
	pipe, ok := node.(*parse.PipeNode)
	if !ok {
		return isTemplateVariable(node)
	}
	command := onlyCommand(pipe)
	if command == nil {
		return false
	}
	function, ok := command.Args[0].(*parse.IdentifierNode)
	if !ok {
		return len(command.Args) == 1 && c.condition(command.Args[0], depth+1)
	}
	args := command.Args[1:]
	switch function.Ident {
	case "eq", "ne", "lt", "le", "gt", "ge":
		if len(args) < 2 || len(args) > 2 && function.Ident != "eq" {
			return false
		}
		for _, arg := range args {
			if _, text := arg.(*parse.StringNode); !c.enter(depth) || !text && !isTemplateVariable(arg) {
				return false
			}
		}
		return true
	case "and", "or", "not":
		if len(args) == 0 || len(args) > 1 && function.Ident == "not" {
			return false
		}
		for _, arg := range args {
			if !c.condition(arg, depth+1) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// onlyCommand returns the command of a pipe that declares no variable and has only one.
func onlyCommand(pipe *parse.PipeNode) *parse.CommandNode {
	if pipe == nil || len(pipe.Decl) > 0 || len(pipe.Cmds) != 1 || len(pipe.Cmds[0].Args) == 0 {
		return nil
	}
	return pipe.Cmds[0]
}

func isTemplateVariable(node parse.Node) bool {
	field, ok := node.(*parse.FieldNode)
	return ok && len(field.Ident) == 1 && slices.Contains(TemplateVariables, field.Ident[0])
}
