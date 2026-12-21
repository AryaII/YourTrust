"""Task handlers for the engine (one module per task type). Each handler reads its input through the TaskContext,
makes model calls through it, validates the output and returns a Result. It never acts on the output (AGENTS.md §8).
"""
