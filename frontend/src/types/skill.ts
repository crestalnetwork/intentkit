/**
 * TypeScript types for Skill API responses
 */

/** An active agent that has a skill enabled. */
export interface SkillAgentRef {
  id: string;
  slug: string | null;
  name: string | null;
}

/**
 * A team skill: a named markdown prompt agents load on demand. Created and
 * edited only through the team lead's skill-manager; the web UI can view and
 * delete them.
 */
export interface TeamSkillWithUsage {
  id: string;
  team_id: string;
  name: string;
  description: string;
  lead_enabled: boolean;
  created_by: string;
  updated_by: string;
  created_at: string;
  updated_at: string;
  used_by: SkillAgentRef[];
}

/** A team skill with its full markdown content. */
export interface TeamSkillDetail extends TeamSkillWithUsage {
  content: string;
}
