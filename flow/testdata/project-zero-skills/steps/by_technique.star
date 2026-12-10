"""Merge the same technique."""

load("@craggy/flow.star", "flow")

def run(ctx):
    return flow.step(ctx, flow.group(id = "by_technique", title = "Merge the same technique", over = "techniques", by = "slug", out = "skills"))
