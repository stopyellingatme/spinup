"""Stub of runner unit A (pre-seed). Unit RA replaces this file. See design.md section 11."""

import dataclasses  # noqa: F401

def build(raw: dict, p, ceiling: float | None):
    raise NotImplementedError('runner unit A')


def memory_at(samples: list, cid: str, t_ns: int):
    raise NotImplementedError('runner unit A')


def pg_idle(samples: list, pg_id: str, limit: float = 0.05, run: int = 3):
    raise NotImplementedError('runner unit A')


def parse_docker_time(text: str):
    raise NotImplementedError('runner unit A')


def parse_pid_stat(text: str):
    raise NotImplementedError('runner unit A')
