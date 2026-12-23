package project

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Shared todos: a Team Project's todos.json holds a list in the apps.Todo
// JSON shape plus the created_by and assignee handles. Changes are typed,
// item-level operations, so two members working on different todos never
// conflict.

// Todo operations.
const (
	TodoAdd    = "add"
	TodoUpdate = "update"
	TodoDone   = "done"
	TodoReopen = "reopen"
	TodoDelete = "delete"
)

var todoIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{3,64}$`)

// NewTodoOp builds an operation with a fresh idempotency key. An "add" gets
// its todo ID here, on the device, so the same operation replayed from the
// offline outbox creates the same todo.
func NewTodoOp(op, id string, todo *Todo) TodoOp {
	now := time.Now()
	out := TodoOp{Key: newItemID("todo-op", now), Op: op, ID: id, Todo: todo}
	if op == TodoAdd {
		t := Todo{}
		if todo != nil {
			t = *todo
		}
		if strings.TrimSpace(t.ID) == "" {
			t.ID = newItemID("td", now)
		}
		out.Todo, out.ID = &t, t.ID
	}
	return out
}

// ParseTodos decodes a todos.json; empty input is an empty list.
func ParseTodos(data []byte) ([]Todo, error) {
	todos := []Todo{}
	if len(strings.TrimSpace(string(data))) == 0 {
		return todos, nil
	}
	if err := json.Unmarshal(data, &todos); err != nil {
		return nil, fmt.Errorf("%w: todos.json is not valid JSON: %v", ErrInvalid, err)
	}
	if todos == nil {
		todos = []Todo{}
	}
	return todos, nil
}

// ApplyTodoOpTo applies one operation to the list and returns the new list
// with the todo the operation created or touched. by is the caller's
// "@handle"; projectID is stamped on what is added.
func ApplyTodoOpTo(todos []Todo, op TodoOp, projectID, by string, now time.Time) ([]Todo, Todo, error) {
	find := func(id string) int {
		for i := range todos {
			if todos[i].ID == id {
				return i
			}
		}
		return -1
	}
	switch op.Op {
	case TodoAdd:
		if op.Todo == nil || strings.TrimSpace(op.Todo.Title) == "" {
			return nil, Todo{}, fmt.Errorf("%w: a todo needs a title", ErrInvalid)
		}
		t := *op.Todo
		t.Title = strings.TrimSpace(t.Title)
		if id := strings.TrimSpace(t.ID); id == "" || !todoIDRE.MatchString(id) {
			t.ID = newItemID("td", now)
		}
		if i := find(t.ID); i >= 0 {
			return todos, todos[i], nil // the same add, replayed
		}
		t.ProjectID = projectID
		t.SessionID, t.CalendarEventID, t.ReminderID = "", "", "" // device-local links
		t.CreatedBy = by
		if t.Created.IsZero() {
			t.Created = now
		}
		if t.Done && t.DoneAt == nil {
			at := now
			t.DoneAt = &at
		}
		return append(todos, t), t, nil

	case TodoUpdate:
		i := find(op.ID)
		if i < 0 {
			return nil, Todo{}, fmt.Errorf("%w: todo %s", ErrNotFound, op.ID)
		}
		if op.Todo == nil {
			return nil, Todo{}, fmt.Errorf("%w: update needs the new fields", ErrInvalid)
		}
		cur := todos[i]
		in := *op.Todo
		if title := strings.TrimSpace(in.Title); title != "" {
			cur.Title = title
		}
		cur.StartAt, cur.Due, cur.DueTime = in.StartAt, in.Due, in.DueTime
		cur.Progress, cur.Priority, cur.Assignee = in.Progress, in.Priority, strings.TrimSpace(in.Assignee)
		todos[i] = cur
		return todos, cur, nil

	case TodoDone, TodoReopen:
		i := find(op.ID)
		if i < 0 {
			return nil, Todo{}, fmt.Errorf("%w: todo %s", ErrNotFound, op.ID)
		}
		if op.Op == TodoDone {
			if !todos[i].Done {
				at := now
				todos[i].Done, todos[i].DoneAt = true, &at
			}
		} else {
			todos[i].Done, todos[i].DoneAt = false, nil
		}
		return todos, todos[i], nil

	case TodoDelete:
		i := find(op.ID)
		if i < 0 {
			return todos, Todo{ID: op.ID}, nil // already gone: deleting is idempotent
		}
		gone := todos[i]
		return append(todos[:i:i], todos[i+1:]...), gone, nil
	}
	return nil, Todo{}, fmt.Errorf("%w: unknown todo operation %q", ErrInvalid, op.Op)
}
