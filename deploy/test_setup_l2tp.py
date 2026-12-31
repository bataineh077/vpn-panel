import importlib.util
import ipaddress
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location('setup_l2tp', Path(__file__).with_name('setup-l2tp.py'))
l2tp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(l2tp)


class SourcePolicyTests(unittest.TestCase):
    def test_explicit_sources(self):
        self.assertEqual(l2tp.allowed_source('any'), 'any')
        self.assertEqual(l2tp.allowed_source('8.8.8.8'), '8.8.8.8')
        for value in ('', '*', '0.0.0.0', '0.0.0.0/0', '192.168.8.1'):
            with self.subTest(value=value), self.assertRaises(ValueError):
                l2tp.allowed_source(value)

    def test_guard_and_cleanup_both_modes(self):
        for source in ('8.8.8.8', 'any'):
            with self.subTest(source=source), tempfile.TemporaryDirectory() as tmp:
                runtime = Path(tmp)
                p = {'allowed_source': source, 'peer_ip': '10.254.73.2'}
                lan = ipaddress.IPv4Network('192.168.8.0/24')
                tunnel = ipaddress.IPv4Network('10.254.73.0/30')
                with patch.object(l2tp, 'RUNTIME', runtime), \
                        patch.object(l2tp, 'profile', return_value=(p, lan, tunnel)), \
                        patch.object(l2tp, 'routes_clear'), \
                        patch.object(l2tp, 'output', return_value=''), \
                        patch.object(l2tp, 'exists', return_value=False), \
                        patch.object(l2tp, 'run') as run:
                    l2tp.guard_up()
                    rules = run.call_args_list[0].kwargs['input']
                    self.assertEqual('ip saddr !=' in rules, source != 'any')
                    self.assertIn('udp dport 1701 meta nfproto ipv6 drop', rules)
                    self.assertIn('iifname "vpnl2tp0" drop', rules)
                    self.assertIn('oifname "vpnl2tp0" drop', rules)
                    self.assertEqual('-s' in l2tp.rule(source), source != 'any')
                    self.assertEqual((runtime / 'guard-owned').read_text(), source)
                    run.assert_any_call('iptables', '-w', '10', '-I', 'INPUT', '1', *l2tp.rule(source))
                    run.reset_mock()
                    with patch.object(l2tp, 'exists', return_value=True):
                        l2tp.guard_down()
                    run.assert_any_call('iptables', '-w', '10', '-D', 'INPUT', *l2tp.rule(source))
                    self.assertFalse((runtime / 'guard-owned').exists())


if __name__ == '__main__':
    unittest.main()
