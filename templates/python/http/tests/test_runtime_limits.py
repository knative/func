import importlib.util
import sys
import types
from pathlib import Path

import pytest


ROOT = Path(__file__).resolve().parents[4]
RUNTIMES = [
    ROOT / "templates/python/scaffolding/instanced-http/service/main.py",
    ROOT / "templates/python/scaffolding/instanced-cloudevents/service/main.py",
]


def load_runtime(path, monkeypatch):
    package = types.ModuleType("func_python")
    package.__path__ = []
    monkeypatch.setitem(sys.modules, "func_python", package)
    for submodule in ("http", "cloudevent"):
        module = types.ModuleType(f"func_python.{submodule}")
        module.serve = lambda handler: None
        monkeypatch.setitem(sys.modules, f"func_python.{submodule}", module)

    function = types.ModuleType("function")
    function.new = lambda: None
    monkeypatch.setitem(sys.modules, "function", function)

    spec = importlib.util.spec_from_file_location("runtime_main", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.mark.parametrize("runtime_path", RUNTIMES)
def test_raise_nofile_limit_raises_soft_limit(runtime_path, monkeypatch):
    resource = types.ModuleType("resource")
    resource.RLIMIT_NOFILE = 7
    resource.RLIM_INFINITY = -1
    resource.getrlimit = lambda _: (1024, 65536)
    calls = []
    resource.setrlimit = lambda kind, limits: calls.append((kind, limits))
    monkeypatch.setitem(sys.modules, "resource", resource)

    load_runtime(runtime_path, monkeypatch).raise_nofile_limit()

    assert calls == [(7, (65536, 65536))]


@pytest.mark.parametrize("runtime_path", RUNTIMES)
def test_raise_nofile_limit_handles_unlimited_hard_limit(runtime_path, monkeypatch):
    resource = types.ModuleType("resource")
    resource.RLIMIT_NOFILE = 7
    resource.RLIM_INFINITY = -1
    resource.getrlimit = lambda _: (1024, -1)
    calls = []
    resource.setrlimit = lambda kind, limits: calls.append((kind, limits))
    monkeypatch.setitem(sys.modules, "resource", resource)

    load_runtime(runtime_path, monkeypatch).raise_nofile_limit()

    assert calls == [(7, (-1, -1))]


@pytest.mark.parametrize("runtime_path", RUNTIMES)
def test_raise_nofile_limit_skips_when_already_at_hard_limit(runtime_path, monkeypatch):
    resource = types.ModuleType("resource")
    resource.RLIMIT_NOFILE = 7
    resource.RLIM_INFINITY = -1
    resource.getrlimit = lambda _: (4096, 4096)
    resource.setrlimit = lambda *_: pytest.fail("setrlimit should not be called")
    monkeypatch.setitem(sys.modules, "resource", resource)

    load_runtime(runtime_path, monkeypatch).raise_nofile_limit()


@pytest.mark.parametrize("runtime_path", RUNTIMES)
def test_raise_nofile_limit_skips_when_resource_is_unavailable(runtime_path, monkeypatch):
    monkeypatch.setitem(sys.modules, "resource", None)

    load_runtime(runtime_path, monkeypatch).raise_nofile_limit()
