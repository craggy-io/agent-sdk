"""each_post."""

load("@craggy/flow.star", "flow")

def run(ctx):
    return flow.step(ctx, flow.for_each(
        id = "each_post",
        over = "posts",
        item = "post",
        steps = [
            flow.agent(id = "find", title = "Find techniques", prompt = "prompts/find.md", input = "post", out = "techniques", schema = "schemas/find.json", many = True, budget = 120),
            flow.keep_if(id = "confident", title = "Keep the confident ones", over = "techniques", field = "confidence", op = ">=", value = 0.7),
        ],
    ))
