# A flow that already has a key (written by an SDK, or another configuration).
terraform import ortyx_flow.dunning key:stripe.dunning

# A flow built in the builder (no key yet), by id. The next apply gives it the configured key in place, so its id and
# trigger URL don't change, and marks it as managed.
terraform import ortyx_flow.dunning id:17
