"""Stub of runner unit A (pre-seed). Unit RA replaces this file. See design.md section 11."""

import dataclasses  # noqa: F401

LABELS = ()


@dataclasses.dataclass(frozen=True)
class Params:
    pass


def params(quick: bool):
    raise NotImplementedError('runner unit A')


def freeze_rates(sat: dict[str, list[float]], rate_a: int | None, cap: int):
    raise NotImplementedError('runner unit A')


def rate_a_suggestion(saturations: list[float]):
    raise NotImplementedError('runner unit A')


def windows_for(phase: str, frozen: dict | None, workloads: list[str], p: Params):
    raise NotImplementedError('runner unit A')


def open_window_s(rate: float, p: Params):
    raise NotImplementedError('runner unit A')


def sweep_steps(own_w2: float, p: Params):
    raise NotImplementedError('runner unit A')


def step_passes(lg: dict | None):
    raise NotImplementedError('runner unit A')


def sustainable(steps: list[dict]):
    raise NotImplementedError('runner unit A')


def sweep_winner(points: list[dict]):
    raise NotImplementedError('runner unit A')


def winner_holds(sweep_score: float, now_score: float, tol: float = 0.05):
    raise NotImplementedError('runner unit A')


def warmup_next(chunks_rps: list[float], p: Params):
    raise NotImplementedError('runner unit A')


def time_to_steady(chunks_rps: list[float], chunk_s: float, final_rps: float):
    raise NotImplementedError('runner unit A')


def app_cpus(app_pool: list[int], cores: int, repeat: int):
    raise NotImplementedError('runner unit A')


def placement_name(app_pool: list[int], cpus: list[int]):
    raise NotImplementedError('runner unit A')


def needs_reseed(seeded_at_s: float, now_s: float, lifetime_s: int):
    raise NotImplementedError('runner unit A')


def ceiling_for(ceilings: dict | None, workload: str, cores: int):
    raise NotImplementedError('runner unit A')


class RetryBook:
    def __init__(self, limit: int = 3):
        raise NotImplementedError('runner unit A')

    def on_failure(self, key: tuple, failure: dict | None, strict: bool):
        raise NotImplementedError('runner unit A')

    def to_json(self):
        raise NotImplementedError('runner unit A')


def refusals(result: dict):
    raise NotImplementedError('runner unit A')
