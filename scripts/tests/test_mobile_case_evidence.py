"""Reject partial, relabelled or inconsistent mobile evidence."""
from pathlib import Path
import sys
import unittest
sys.path.insert(0,str(Path(__file__).resolve().parents[1]))
from integration.native_results import EvidenceError
from integration.native_scenarios import case_names, check_matrix
from integration import cross_group


class MobileEvidenceTests(unittest.TestCase):
    def test_reverse_revocation_only_adds_ios(self):
        self.assertEqual(case_names('group-revoke-ios','ios'),('revocation',))
        self.assertEqual(case_names('group-revoke-ios','android'),())

    def test_existing_android_survivor_counts_cannot_be_relabelled(self):
        rows = {p:cross_group.expected_facts(p) for p in cross_group.MATRIX}
        with self.assertRaises(ValueError):
            check_matrix('group-revoke-ios',rows)
        for phase in ('survivor','stable','done'):
            roles=rows[phase]['roles']
            roles['bob_android'],roles['bob_ios']=roles['bob_ios'],roles['bob_android']
        check_matrix('group-revoke-ios',rows)
        with self.assertRaises(ValueError):
            check_matrix('group-files-devices',rows)

    def test_vault_needs_two_processes_and_cleanup(self):
        from integration.mobile_case_evidence import verify_vault
        logs={k:'NATIVE_VAULT_PROBE phase='+k+' runtime_pid='+str(i)+'\nAll tests passed!'
              for k,i in [('write',123),('verify',456)]}
        row=dict(vault_distinct_processes=True,vault_cleanup_verified=True)
        verify_vault(row,logs)
        for k in row:
            with self.assertRaises(EvidenceError):
                verify_vault({**row,k:False},logs)
        for bad in ('123','0'):
            with self.assertRaises(EvidenceError):
                verify_vault(row,dict(logs,verify=logs['verify'].replace('456',bad)))

    def test_missing_pid_or_wrong_phase_cannot_prove_vault(self):
        from integration.mobile_case_evidence import verify_vault
        for bad in ('', 'NATIVE_VAULT_PROBE phase=write runtime_pid=444'):
            with self.assertRaises(EvidenceError):
                verify_vault(dict(vault_distinct_processes=True,vault_cleanup_verified=True),
                             dict(write='NATIVE_VAULT_PROBE phase=write runtime_pid=123',verify=bad))

    def test_keep_install_only_for_exported_ios_test_probes(self):
        from integration.mobile_case_evidence import ios_probe_args
        args=['test','integration_test/native_storage_test.dart']
        self.assertEqual(ios_probe_args('resume-storage',args,True),args+['--no-uninstall'])
        self.assertEqual(ios_probe_args('activity',args,False),args)
        self.assertEqual(ios_probe_args('shared',args,True),args)
        self.assertEqual(ios_probe_args('resume-driver',['drive'],True),['drive'])

    def test_restore_default_uninstall_between_ios_test_installs(self):
        from integration.mobile_case_evidence import finish_ios_probe
        calls=[]
        finish_ios_probe('resume-storage','owned-id',calls.append)
        finish_ios_probe('resume-driver','owned-id',calls.append)
        self.assertEqual(calls,[['uninstall','owned-id','com.enterpriseim.client']])
