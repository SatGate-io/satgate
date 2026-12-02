"""UTC-only timestamp parsing in every public v2 reader."""
import sys
from datetime import datetime, timezone
from unittest.mock import patch

import pytest

from test_reader_compatibility import PACK_READERS, V2_PACK_READERS, load_pack
from test_rfc3339_fraction import _Py39DateTime


@pytest.mark.parametrize('name', sorted(V2_PACK_READERS))
def test_v2_timestamp_python39_all_copies(name):
    path = PACK_READERS[name].with_name('receipt_decision_v2.py')
    reader = load_pack(path, 'timestamp_v2')
    base = '2026-07-15T12:56:55'
    # The existing grammar also allows more than nine digits.
    digits = '1234567891'
    for size, micros in enumerate((0, 100000, 120000, 123000, 123400, 123450,
                                   123456, 123456, 123456, 123456, 123456)):
        value = base + ('.' + digits[:size] if size else '') + 'Z'
        expected = datetime(2026, 7, 15, 12, 56, 55, micros, tzinfo=timezone.utc)
        if sys.version_info >= (3, 11):
            assert expected == datetime.fromisoformat(value[:-1] + '+00:00')
        assert reader.timestamp(value) == expected
        with patch.object(reader, 'datetime', _Py39DateTime):
            assert reader.timestamp(value) == expected

    for value in (base + '+00:00', base + ',123Z', base[:-3] + 'Z',
                  base + '.Z', base + 'z', base + 'Z\n'):
        # Test the grammar error, not a coincidental fromisoformat rejection.
        with pytest.raises(reader.InvalidV2):
            reader.timestamp(value)
        with patch.object(reader, 'datetime', _Py39DateTime), pytest.raises(reader.InvalidV2):
            reader.timestamp(value)

    for value in ('2026-02-29T12:56:55.1Z', '2026-07-15T12:56:60.1Z'):
        with pytest.raises(ValueError):
            reader.timestamp(value)
        with patch.object(reader, 'datetime', _Py39DateTime), pytest.raises(ValueError):
            reader.timestamp(value)
