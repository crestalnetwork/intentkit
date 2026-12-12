package lead

import (
	"context"
	"fmt"

	"github.com/crestalnetwork/intentkit/server/autonomous"
	"github.com/crestalnetwork/intentkit/server/tool"
)

type addTaskInput struct {
	Cron          string  `json:"cron" description:"Cron expression for scheduling"`
	Prompt        string  `json:"prompt" description:"Special prompt for autonomous operation"`
	Name          *string `json:"name,omitempty" description:"Display name of the task"`
	Description   *string `json:"description,omitempty" description:"Description of the task"`
	Enabled       *bool   `json:"enabled,omitempty" description:"Whether the task is enabled (default true)"`
	TargetAgentID *string `json:"target_agent_id,omitempty" description:"Optional team agent to run the task on directly. Leave empty to let the team lead read the prompt and decide which agent to delegate to."`
}

type editTaskInput struct {
	TaskID           string  `json:"task_id" description:"The unique identifier of the autonomous task to edit"`
	Name             *string `json:"name,omitempty" description:"Display name of the task"`
	Description      *string `json:"description,omitempty" description:"Description of the task"`
	Cron             *string `json:"cron,omitempty" description:"Cron expression"`
	Prompt           *string `json:"prompt,omitempty" description:"Special prompt"`
	Enabled          *bool   `json:"enabled,omitempty" description:"Whether enabled"`
	TargetAgentID    *string `json:"target_agent_id,omitempty" description:"Pin the task to run directly on this team agent."`
	ClearTargetAgent bool    `json:"clear_target_agent,omitempty" description:"Set true to un-pin the target agent so the task runs via the team lead instead. Ignored when target_agent_id is also provided."`
}

// taskTools builds the task-manager's tools over the autonomous service.
func (l *Lead) taskTools(t *leadTools) {
	t.listTasks = teamTool(tool.Spec{
		Name:  "lead_list_autonomous_tasks",
		Title: "List Autonomous Tasks",
		Description: "List all autonomous tasks of the team. Returns details about each task " +
			"including scheduling, prompts, target agent, and status.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		tasks, err := autonomous.List(ctx, l.env.DB, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"tasks": tasks})
	})

	t.addTask = teamTool(tool.Spec{
		Name:  "lead_add_autonomous_task",
		Title: "Add Autonomous Task",
		Description: "Add a new autonomous task to the team. Tasks run on a cron schedule. " +
			"Provide a cron expression. Set target_agent_id to pin the task to a " +
			"specific agent; otherwise the team lead decides delegation from the " +
			"prompt. " +
			"If the user wants a condition task, add a 5 minute task (using cron) to " +
			"check the condition. If the user does not explicitly state that the " +
			"condition task should run continuously, instruct the task to delete " +
			"itself after successful execution. ",
	}, func(ctx context.Context, s *tool.Scope, teamID string, in addTaskInput) (tool.Result, error) {
		task, err := autonomous.Add(ctx, l.env, teamID, s.UserID, autonomous.TaskInput{
			TargetAgentID: deref(in.TargetAgentID), Name: deref(in.Name), Description: deref(in.Description),
			Cron: in.Cron, Prompt: in.Prompt, Enabled: in.Enabled,
		})
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"task": task})
	})

	t.editTask = teamTool(tool.Spec{
		Name:  "lead_edit_autonomous_task",
		Title: "Edit Autonomous Task",
		Description: "Edit an existing team autonomous task. Only provided fields are " +
			"updated; omitted fields keep their current values.",
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in editTaskInput) (tool.Result, error) {
		patch := autonomous.TaskPatch{TargetAgentID: in.TargetAgentID, Name: in.Name, Description: in.Description,
			Cron: in.Cron, Prompt: in.Prompt, Enabled: in.Enabled}
		// An empty target clears the pin, so the task runs via the lead.
		if in.ClearTargetAgent && in.TargetAgentID == nil {
			patch.TargetAgentID = new("")
		}
		task, err := autonomous.Update(ctx, l.env, teamID, in.TaskID, patch)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"task": task})
	})

	t.deleteTask = teamTool(tool.Spec{
		Name:  "lead_delete_autonomous_task",
		Title: "Delete Autonomous Task",
		Description: "Delete a team autonomous task. Requires the task_id to identify which " +
			"task to remove.",
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in struct {
		TaskID string `json:"task_id" description:"The unique identifier of the autonomous task to delete"`
	}) (tool.Result, error) {
		if err := autonomous.Delete(ctx, l.env, teamID, in.TaskID); err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"success": true, "message": fmt.Sprintf("Successfully deleted autonomous task %s", in.TaskID)})
	})

}
