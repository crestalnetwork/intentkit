package systools

import (
	"context"
	"strings"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Prompt text ported from langchain's TodoListMiddleware (MIT).
const writeTodosDescription = `Use this tool to create and manage a structured task list for your current work session. This helps you track progress and organize complex tasks.

Only use this tool if you think it will be helpful in staying organized. If the user's request is trivial and takes less than 3 steps, it is better to NOT use this tool and just do the task directly.

## When to Use This Tool
Use this tool in these scenarios:

1. Complex multi-step tasks - When a task requires 3 or more distinct steps or actions
2. Non-trivial and complex tasks - Tasks that require careful planning or multiple operations
3. User explicitly requests todo list - When the user directly asks you to use the todo list
4. User provides multiple tasks - When users provide a list of things to be done (numbered or comma-separated)
5. The plan may need future revisions or updates based on results from the first few steps

## How to Use This Tool
1. When you start working on a task - Mark it as in_progress BEFORE beginning work.
2. After completing a task - Mark it as completed and add any new follow-up tasks discovered during implementation.
3. You can also update future tasks, such as deleting them if they are no longer necessary, or adding new tasks that are necessary. Don't change previously completed tasks.
4. You can make several updates to the todo list at once. For example, when you complete a task, you can mark the next task you need to start as in_progress.

## When NOT to Use This Tool
It is important to skip using this tool when:
1. There is only a single, straightforward task
2. The task is trivial and tracking it provides no benefit
3. The task can be completed in less than 3 trivial steps
4. The task is purely conversational or informational

## Task States and Management

1. **Task States**: Use these states to track progress:
    - pending: Task not yet started
    - in_progress: Currently working on (you can have multiple tasks in_progress at a time if they are not related to each other and can be run in parallel)
    - completed: Task finished successfully

2. **Task Management**:
    - Update task status in real-time as you work
    - Mark tasks complete IMMEDIATELY after finishing (don't batch completions)
    - Complete current tasks before starting new ones
    - Remove tasks that are no longer relevant from the list entirely
    - IMPORTANT: When you write this todo list, you should mark your first task (or tasks) as in_progress immediately!.
    - IMPORTANT: Unless all tasks are completed, you should always have at least one task in_progress.

3. **Task Completion Requirements**:
    - ONLY mark a task as completed when you have FULLY accomplished it
    - If you encounter errors, blockers, or cannot finish, keep the task as in_progress
    - When blocked, create a new task describing what needs to be resolved
    - Never mark a task as completed if:
        - There are unresolved issues or errors
        - Work is partial or incomplete
        - You encountered blockers that prevent completion
        - You couldn't find necessary resources or dependencies
        - Quality standards haven't been met

4. **Task Breakdown**:
    - Create specific, actionable items
    - Break complex tasks into smaller, manageable steps
    - Use clear, descriptive task names
    - Write task content in the language the user is speaking

Being proactive with task management ensures you complete all requirements successfully
Remember: If you only need to make a few tool calls to complete a task, and it is clear what you need to do, it is better to just do the task directly and NOT call this tool at all.

## When You Finish
` + "`write_todos`" + ` tracks your work; it does not deliver the answer. Whatever the user asked for — computations, summaries, comparisons, data — must appear as text content in a message after your final ` + "`write_todos`" + ` call. Marking the last todo complete is not itself an answer to the user.`

const writeTodosPrompt = "## `write_todos`\n\n" +
	"You have access to the `write_todos` tool to help you manage and plan complex objectives.\n" +
	"Use this tool for complex objectives to ensure that you are tracking each necessary step.\n" +
	"This tool is very helpful for planning complex objectives, and for breaking down these larger complex objectives into smaller steps.\n\n" +
	"It is critical that you mark todos as completed as soon as you are done with a step. Do not batch up multiple steps before marking them as completed.\n" +
	"For simple objectives that only require a few steps, it is better to just complete the objective directly and NOT use this tool.\n" +
	"Writing todos takes time and tokens, use it when it is helpful for managing complex many-step problems! But not for simple few-step requests.\n\n" +
	"## Important To-Do List Usage Notes to Remember\n\n" +
	"- The `write_todos` tool should never be called multiple times in parallel.\n" +
	"- Don't be afraid to revise the To-Do list as you go. New information may reveal new tasks that need to be done, or old tasks that are irrelevant.\n\n" +
	"## Finishing a task\n\n" +
	"When you finish all work, write your final answer in the message AFTER your last `write_todos` call — not in the same turn as that call. " +
	"Start the final message with the substantive content the user asked for — the data, computation, summary, or analysis. " +
	"The user wants the result, not confirmation that the work is done.\n\n"

type todo struct {
	Content string `json:"content" description:"The task description"`
	Status  string `json:"status" enum:"pending,in_progress,completed" description:"Task state"`
}

type writeTodosInput struct {
	Todos []todo `json:"todos" description:"The full todo list. Each call replaces the previous list entirely, so always provide every remaining item."`
}

var statusMarkers = map[string]string{"pending": "[ ]", "in_progress": "[~]", "completed": "[x]"}

func renderTodos(todos []models.TodoItem) string {
	lines := make([]string, len(todos))
	for i, t := range todos {
		marker, ok := statusMarkers[t.Status]
		if !ok {
			marker = "[ ]"
		}
		lines[i] = "- " + marker + " " + t.Content
	}
	return strings.Join(lines, "\n")
}

var writeTodos = tool.New(tool.Spec{
	Name:             "write_todos",
	Title:            "Write Todos",
	Description:      writeTodosDescription,
	InteractiveOnly:  true,
	NoDisplayMessage: true,
}, func(ctx context.Context, in writeTodosInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	items := make([]models.TodoItem, 0, len(in.Todos))
	for _, t := range in.Todos {
		if _, ok := statusMarkers[t.Status]; !ok {
			t.Status = "pending"
		}
		items = append(items, models.TodoItem{Content: t.Content, Status: t.Status})
	}
	if err := models.SaveTodos(ctx, s.Env.DB, s.Agent.ID, s.ChatID, items); err != nil {
		return tool.Result{}, err
	}
	if len(items) == 0 {
		return tool.Text("Todo list cleared."), nil
	}
	return tool.Text("Todo list updated:\n" + renderTodos(items)), nil
})

// todosSection adds the todo guidance and, when the thread has an open
// list, that list. A list whose items are all completed is cleared here,
// so a finished task never leaks into the next one.
func todosSection(ctx context.Context, s *tool.Scope) (string, error) {
	if !s.IsInteractive() {
		return "", nil
	}
	todos := s.Todos
	if len(todos) == 0 {
		return writeTodosPrompt, nil
	}
	open := false
	for _, t := range todos {
		if t.Status != "completed" {
			open = true
			break
		}
	}
	if !open {
		return writeTodosPrompt, models.SaveTodos(ctx, s.Env.DB, s.Agent.ID, s.ChatID, nil)
	}
	return writeTodosPrompt + "## Current Todo List\n\n" +
		"Your todo list at the start of this turn; `write_todos` results in the conversation are newer.\n\n" +
		renderTodos(todos) + "\n\n", nil
}
