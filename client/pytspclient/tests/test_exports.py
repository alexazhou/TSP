"""顶层导出：TSP_ERROR_OPERATION_CANCELLED 必须能从 pytspclient 直接拿到，并在 __all__ 中。"""

import pytspclient
from pytspclient import types


def test_operation_cancelled_exported():
    assert "TSP_ERROR_OPERATION_CANCELLED" in pytspclient.__all__
    assert pytspclient.TSP_ERROR_OPERATION_CANCELLED == "operation/cancelled"
    assert pytspclient.TSP_ERROR_OPERATION_CANCELLED == types.TSP_ERROR_OPERATION_CANCELLED


def test_all_names_are_resolvable():
    for name in pytspclient.__all__:
        assert hasattr(pytspclient, name), f"__all__ 里的 {name} 在 pytspclient 上取不到"
