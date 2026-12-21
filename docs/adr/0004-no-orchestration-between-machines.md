# No orchestration between machines

Nori manages many machines but does not turn them into a cluster. A person chooses the machine where each app runs. There is no scheduler, no automatic failover and no private network between apps on different machines. When a machine goes down, Nori reports it and a person decides what to do.

These three features are what make Kubernetes and Swarm heavy, and they would consume the project's budget for simplicity and memory. Anyone who needs them is better served by those tools.
