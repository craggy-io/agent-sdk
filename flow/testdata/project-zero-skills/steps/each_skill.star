"""each_skill."""

load("@craggy/flow.star", "flow")

def run(ctx):
    return flow.step(ctx, flow.for_each(
        id = "each_skill",
        over = "skills",
        item = "skill",
        steps = [
            flow.ask(id = "write", title = "Write SKILL.md", prompt = "prompts/write.md", input = "skill", out = "text", model = "med", max_tokens = 3000),
            flow.save(id = "save", title = "Save to the pack", path = "skills/{skill.slug}/SKILL.md", text = "text"),
        ],
    ))
