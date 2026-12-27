import hashlib
import importlib.util
import unittest
from pathlib import Path
spec=importlib.util.spec_from_file_location('apply_gates',Path(__file__).with_name('test-import-apply.py'))
gates=importlib.util.module_from_spec(spec);spec.loader.exec_module(gates)
def hashlib_sha(name):
 p=Path(name)
 if not p.is_absolute():p=Path(__file__).resolve().parents[1]/p
 return hashlib.sha256(p.read_bytes()).hexdigest()
class ApplyGateTests(unittest.TestCase):
 def events(self):
  rows=[dict(name=k,exit_code=0,counts=dict(top_pass=1,sub_pass=1,fail=0,skip=0),executed_tests=gates.REQUIRED_TESTS[k]) for k in gates.REQUIRED_GATES]
  rows.extend(dict(name=k,exit_code=0) for k in gates.REQUIRED_COMMANDS)
  rows.append(dict(name='cleanup',removed=True))
  return rows
 def test_required_only_mode_and_paired_registration(self):
  args=gates.parse_arguments(['--source-commit','a'*40,'--output-dir','/private/tmp/new','--required-only'])
  self.assertTrue(args.required_only)
  fields=gates.full_suite_fields(args,'a'*40)
  self.assertEqual(fields['full_suite_status'],'not_executed');self.assertFalse(fields['full_suite_passed']);self.assertEqual(fields['full_suite_source_commit'],'')
  default=gates.parse_arguments(['--source-commit','a'*40,'--output-dir','/private/tmp/new'])
  self.assertFalse(default.required_only)
  for extra in [['--required-only','--reuse-full-suite','/tmp/prior'],['--resource-owner','b'*32],['--resource-registry','/tmp/registry'],['--resource-owner','bad','--resource-registry','/tmp/registry']]:
   with self.assertRaises(SystemExit):gates.parse_arguments(['--source-commit','a'*40,'--output-dir','/tmp/new']+extra)
 def test_provenance_accepts_p5_additions_but_keeps_import_and_history_frozen(self):
  names=['db/migrations/000022_import_batches.'+direction+'.sql' for direction in ['up','down']]
  actual={name:hashlib_sha(name) for name in names}
  extra={str(p.relative_to(Path(__file__).resolve().parents[1])):hashlib_sha(str(p)) for p in Path(__file__).resolve().parents[1].joinpath('db/migrations').glob('00002[3456]*.sql')}
  self.assertTrue(extra)
  result=gates.validate_migration_provenance(names+list(extra),{**actual,**extra},required_only=True)
  self.assertEqual(set(result),set(names+list(extra)))
  for changed in [{**actual,**extra,name:'0'*64} for name in names+list(extra)]:
   with self.assertRaises(ValueError):gates.validate_migration_provenance(names+list(extra),changed,required_only=True)
  with self.assertRaises(ValueError):gates.validate_migration_provenance(names+list(extra),{**actual,**extra},required_only=False)
  with self.assertRaises(ValueError):gates.validate_migration_provenance(names+['db/migrations/000001_group_foundation.up.sql'],actual,required_only=True)
  with self.assertRaises(ValueError):gates.validate_migration_provenance(names+['db/migrations/000027_future.up.sql'],actual,required_only=True)
  one_extra=next(iter(extra))
  with self.assertRaises(ValueError):gates.validate_migration_provenance(names+[one_extra],{**actual,**extra},required_only=True)
  self.assertEqual(set(gates.validate_migration_provenance(names,actual,required_only=False)),set(names))
 def test_required_integration_pins_both_auth_migrations_only(self):
  root=Path(__file__).resolve().parents[1]
  hashes={str(p.relative_to(root)):hashlib_sha(p) for p in
          (root/'db/migrations').glob('00002[2-8]_*.sql')}
  self.assertEqual(len(hashes),14)
  self.assertEqual(gates.validate_migration_provenance(list(hashes),hashes,required_only=True),sorted(hashes))
  with self.assertRaises(ValueError):
   gates.validate_migration_provenance(list(hashes),hashes,required_only=False)
  for name in hashes:
   if not name.startswith(('db/migrations/000027_', 'db/migrations/000028_')):continue
   with self.subTest(name=name):
    with self.assertRaises(ValueError):
     gates.validate_migration_provenance(list(hashes),{**hashes,name:'0'*64},required_only=True)
    with self.assertRaises(ValueError):
     gates.validate_migration_provenance([n for n in hashes if n!=name],hashes,required_only=True)
  future={**hashes,**{'db/migrations/000029_future.'+direction+'.sql':'0'*64 for direction in ('up','down')}}
  with self.assertRaises(ValueError):
   gates.validate_migration_provenance(list(future),future,required_only=True)
 def test_positive(self):self.assertTrue(gates.validate_required_gates(self.events())['required_gates_passed'])
 def test_missing_skip_failure_zero_duplicate_and_cleanup(self):
  for case in ['missing','skip','fail','zero','duplicate','cleanup','command']:
   rows=self.events()
   if case=='missing':rows.pop(0)
   elif case in ['skip','fail']:rows[0]['counts'][case]=1
   elif case=='zero':rows[0]['counts']['top_pass']=0
   elif case=='duplicate':rows.append(dict(rows[0]))
   elif case=='cleanup':rows[-1]['removed']=False
   elif case=='command':rows=[r for r in rows if r['name']!='vet_all']
   self.assertFalse(gates.validate_required_gates(rows)['required_gates_passed'],case)
 def test_names_and_real_database_evidence(self):
  for name in gates.REQUIRED_GATES:
   rows=self.events();next(r for r in rows if r['name']==name)['executed_tests']=['TestPureFunctionOnly']
   self.assertFalse(gates.validate_required_gates(rows)['required_gates_passed'],name)
 def test_full_suite_independent(self):
  rows=self.events()+[dict(name='full_suite',exit_code=1,counts=dict(top_pass=10,fail=1,skip=1),failed_tests=['legacy'],skipped_tests=['missing-fixture'])]
  result=gates.validate_required_gates(rows);self.assertTrue(result['required_gates_passed']);self.assertFalse(result['full_suite_passed']);self.assertEqual(result['failed_tests'],['legacy'])
if __name__=='__main__':unittest.main()
