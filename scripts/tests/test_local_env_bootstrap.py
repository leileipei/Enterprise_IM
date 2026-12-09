"""Wiring contract for the first-admin bootstrap step of the local stack.

These tests parse integration/local_env.py with ast and assert the *shape* of
the wiring only: the bootstrap binary is built alongside the services, the
one-shot command is run exactly once between api-ready and console-ready, over
the api role's own DSN, with the enable flag spelled out and no credential
file, and a non-zero exit aborts the run.

They start nothing and prove nothing about whether that stack actually comes
up - the real-stack verification in the acceptance record owns that, and so
does the fact that a wrong membership id would only surface at run time.
Substring matching was rejected deliberately: every assertion below needs call
structure or source order, which a grep cannot give without silently passing
once the code is renamed or reordered.
"""
import ast
from pathlib import Path
import sys
import unittest

sys.path.insert(0,str(Path(__file__).resolve().parents[1]))

SOURCE=Path(__file__).resolve().parents[1]/'integration'/'local_env.py'
MEMBERSHIP='00000000-0000-4000-8000-000000000241'
ROLES=['im-local-test-idp','im-api','im-bootstrap-admin','im-outbox-worker','im-receipt-worker']
BOOTSTRAP='bootstrap-admin'

class LocalEnvironmentBootstrapWiringTests(unittest.TestCase):
 def setUp(self):
  self.tree=ast.parse(SOURCE.read_text())
  methods={}
  for node in ast.walk(self.tree):
   if isinstance(node,ast.ClassDef):
    for child in node.body:
     if isinstance(child,ast.FunctionDef):methods.setdefault(child.name,child)
  for name in ['build','setup']:self.assertIn(name,methods,'local_env.py lost the %s() method'%name)
  self.build,self.setup=methods['build'],methods['setup']
 def constants(self,node):return [n.value for n in ast.walk(node) if isinstance(n,ast.Constant) and isinstance(n.value,str)]
 def names(self,node):return {n.id for n in ast.walk(node) if isinstance(n,ast.Name)}
 def calls(self,node,label):
  found=[]
  for child in ast.walk(node):
   if isinstance(child,ast.Call):
    func=child.func
    tag=func.id if isinstance(func,ast.Name) else func.attr if isinstance(func,ast.Attribute) else None
    if tag==label:found.append(child)
  return found
 def assignments(self,node):
  mapping={}
  for child in ast.walk(node):
   if isinstance(child,ast.Assign) and len(child.targets)==1 and isinstance(child.targets[0],ast.Name):mapping[child.targets[0].id]=child.value
  return mapping
 def resolve(self,node,depth=4):
  for _ in range(depth):
   if not isinstance(node,ast.Name):return node
   node=self.assignments(self.setup).get(node.id)
   if node is None:return None
  return node
 def string_pairs(self,node):
  pairs={}
  for child in ast.walk(node):
   if isinstance(child,ast.Dict):
    for key,value in zip(child.keys,child.values):
     if isinstance(key,ast.Constant) and isinstance(key.value,str):pairs[key.value]=value
  return pairs
 def bootstrap_call(self):
  found=[call for call in self.calls(self.setup,'run_command') if call.args and isinstance(call.args[0],ast.Constant) and call.args[0].value==BOOTSTRAP]
  self.assertEqual(len(found),1,'setup() must run the bootstrap command exactly once')
  return found[0]
 def test_build_compiles_the_bootstrap_binary_alongside_the_services(self):
  pinned=[node for node in ast.walk(self.build) if isinstance(node,ast.List) and node.elts and [e.value for e in node.elts if isinstance(e,ast.Constant)]==ROLES]
  self.assertEqual(len(pinned),1,'expected exactly one literal role list in build() and it must name the bootstrap binary')
 def test_setup_runs_bootstrap_once_between_api_ready_and_console_ready(self):
  line=self.bootstrap_call().lineno
  api_ready=[call for call in self.calls(self.setup,'mark_ready') if len(call.args)==1 and isinstance(call.args[0],ast.Name) and call.args[0].id=='api']
  console=[call for call in self.calls(self.setup,'wait_for') if call.args and getattr(call.args[0],'id',getattr(call.args[0],'attr',None))=='console_ready']
  self.assertEqual((len(api_ready),len(console)),(1,1),'the api-ready and console-ready anchors moved; re-pin this test')
  self.assertLess(api_ready[0].lineno,line,'bootstrap must not run before the api is up')
  self.assertLess(line,console[0].lineno,'bootstrap must run before the console is expected to be usable')
 def test_setup_passes_a_membership_request_and_no_creation_request(self):
  call=self.bootstrap_call()
  self.assertGreaterEqual(len(call.args),4,'run_command(name,kind,source,argv,...) lost its argv argument')
  argv=self.resolve(call.args[3])
  self.assertIsNotNone(argv,'could not resolve the bootstrap argv expression')
  values=self.constants(argv)
  for expected in ['-tenant','local-im','-membership',MEMBERSHIP]:self.assertIn(expected,values)
  for absent in ['-organization','-employee-no','-display-name']:self.assertNotIn(absent,values,'membership mode cannot also carry the creation-mode flags')
 def test_setup_enables_the_command_over_the_api_role_dsn_and_seeds_no_credential(self):
  call=self.bootstrap_call()
  self.assertGreaterEqual(len(call.args),6,'run_command(name,kind,source,argv,cwd,env,...) lost its env argument')
  env=self.resolve(call.args[5])
  self.assertIsNotNone(env,'could not resolve the bootstrap environment expression')
  pairs=self.string_pairs(env)
  self.assertEqual(getattr(pairs.get('IM_BOOTSTRAP_ADMIN_ENABLED',None),'value',None),'true','the enable flag must be spelled out, not inherited from the caller')
  self.assertIn('IM_DATABASE_URL',pairs,'bootstrap must run over an explicit DSN')
  dsn=self.resolve(pairs['IM_DATABASE_URL'])
  self.assertIsNotNone(dsn)
  self.assertNotIsInstance(dsn,ast.Constant,'the DSN must not be a literal in this file')
  self.assertIn('role',self.names(dsn),'bootstrap should reuse the api role DSN, so the run also proves that role may write the grant')
  self.assertNotIn('IM_BOOTSTRAP_ADMIN_PASSWORD_FILE',pairs,'membership mode seeds no credential; it must not be offered one')
 def test_setup_does_not_launch_bootstrap_and_fails_closed_on_its_exit(self):
  for call in self.calls(self.setup,'launch'):self.assertNotIn(BOOTSTRAP,self.constants(call),'bootstrap exits on its own; launch/wait_for would read that exit as a crash')
  raises=[node for node in ast.walk(self.setup) if isinstance(node,ast.Raise) and 'local_bootstrap_admin_failed' in self.constants(node)]
  self.assertEqual(len(raises),1,'a bootstrap failure must abort the run under one stable error name')
  guard=[node for node in self.calls(self.setup,'checkpoint') if raises[0].lineno-1<=node.lineno<=raises[0].lineno]
  self.assertTrue(guard,'the failure path must checkpoint before it raises')
if __name__=='__main__':unittest.main()