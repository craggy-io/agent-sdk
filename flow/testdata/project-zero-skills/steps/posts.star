"""Project Zero posts since 2019."""

load("@craggy/flow.star", "flow")

def run(ctx):
    return flow.step(ctx, flow.read(id = "posts", title = "Project Zero posts since 2019", input = "posts"))
