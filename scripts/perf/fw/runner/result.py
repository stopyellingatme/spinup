"""Stub of runner unit A (pre-seed). Unit RA replaces this file. See design.md section 11."""

import dataclasses  # noqa: F401

SCHEMA = "fwbench-result/1"


def new_result(meta: dict, plan: dict):
    raise NotImplementedError('runner unit A')


def new_framework(descriptor: dict, sha256: str):
    raise NotImplementedError('runner unit A')


def add_repeat(res, fw_id, cores, phase, rep):
    raise NotImplementedError('runner unit A')


def add_dropped(res, fw_id, cores, attempt):
    raise NotImplementedError('runner unit A')


def set_frozen(res, fw_id, cores, frozen):
    raise NotImplementedError('runner unit A')


def set_sustainable(res, fw_id, cores, sweep):
    raise NotImplementedError('runner unit A')


def set_starts(res, fw_id, cores, samples_ms, warmup_ms):
    raise NotImplementedError('runner unit A')


def fail_framework(res, fw_id, step, detail, conformance=None, log_tail=None):
    raise NotImplementedError('runner unit A')


def aggregate(res):
    raise NotImplementedError('runner unit A')


def validate(res):
    raise NotImplementedError('runner unit A')


def load(path):
    raise NotImplementedError('runner unit A')


def write_atomic(path, res):
    raise NotImplementedError('runner unit A')


def public(res, repo_path, home, hostname):
    raise NotImplementedError('runner unit A')


def baseline_paths(repo, cpu):
    raise NotImplementedError('runner unit A')


def write_baseline(result_path, repo=None):
    raise NotImplementedError('runner unit A')
