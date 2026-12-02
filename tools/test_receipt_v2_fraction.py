"""UTC-only timestamp parsing in every public v2 reader."""
import sys
import unittest
from datetime import datetime, timezone
from unittest.mock import patch

from test_reader_compatibility import PACK_READERS, V2_PACK_READERS, load_pack
from test_rfc3339_fraction import _Py39DateTime


class ReceiptV2Fraction(unittest.TestCase):
    def test_v2_timestamp_fraction_forms(self):
        base = '2026-07-15T12:56:55'
        # The existing grammar also allows more than nine digits.
        digits = '1234567891'
        micros_by_width = (0, 100000, 120000, 123000, 123400, 123450,
                           123456, 123456, 123456, 123456, 123456)
        grammar_errors = (base + '+00:00', base + ',123Z', base[:-3] + 'Z',
                          base + '.Z', base + 'z', base + 'Z\n', base + 'Zx',
                          base.replace('T', 't') + 'Z', base.replace('T', ' ') + 'Z')
        clock_errors = ('2026-02-29T12:56:55.1Z', '2026-07-15T12:56:60.1Z',
                        '2026-11-15T24:00:00Z', '2026-11-15T24:00:00.000Z',
                        '2026-11-15T25:00:00Z', '2026-11-15T12:60:00Z',
                        '2026-11-00T12:00:00Z', '2026-00-15T12:00:00Z',
                        '2026-13-15T12:00:00Z')
        for name in sorted(V2_PACK_READERS):
            with self.subTest(reader=name):
                path = PACK_READERS[name].with_name('receipt_decision_v2.py')
                reader = load_pack(path, 'timestamp_v2')
                for size, micros in enumerate(micros_by_width):
                    fractions = ((digits[:size], micros),)
                    if size:
                        trailing = digits[:size - 1] + '0'
                        fractions += ((trailing, int(trailing[:6].ljust(6, '0'))),)
                    for fraction, expected_micros in fractions:
                        value = base + ('.' + fraction if fraction else '') + 'Z'
                        with self.subTest(value=value):
                            expected = datetime(2026, 7, 15, 12, 56, 55, expected_micros,
                                                tzinfo=timezone.utc)
                            if sys.version_info >= (3, 11):
                                self.assertEqual(expected, datetime.fromisoformat(value[:-1] + '+00:00'))
                            self.assertEqual(reader.timestamp(value), expected)
                            with patch.object(reader, 'datetime', _Py39DateTime):
                                self.assertEqual(reader.timestamp(value), expected)

                for error, values in ((reader.InvalidV2, grammar_errors), (ValueError, clock_errors)):
                    for value in values:
                        with self.subTest(value=value):
                            with self.assertRaises(error):
                                reader.timestamp(value)
                            with patch.object(reader, 'datetime', _Py39DateTime), self.assertRaises(error):
                                reader.timestamp(value)
