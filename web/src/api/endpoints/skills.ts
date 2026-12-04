import type { FeaturedSkill, SkillSearchHit } from '../types'
import { request } from '../runtime'

const skillsEndpoints = {
  // Live agent-skills search over the GitHub topic:agent-skills ecosystem.
  searchSkills: (q: string) =>
    request<{ query: string; results: SkillSearchHit[] }>(
      `/api/skills/search?q=${encodeURIComponent(q)}`
    ),
  featuredSkills: () => request<{ skills: FeaturedSkill[] }>('/api/skills/featured'),
}

export default skillsEndpoints