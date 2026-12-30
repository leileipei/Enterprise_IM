#!/usr/bin/env python3
"""Check native-client evidence offline. Does not launch builds or device tests."""
import argparse
import json
from pathlib import Path
import sys
import struct
import subprocess
import zipfile
from integration.native_results import EvidenceError, assess, read_json


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repo',type=Path,default=Path(__file__).resolve().parents[1])
    parser.add_argument('--source',required=True,help='full immutable Git commit')
    inputs=parser.add_mutually_exclusive_group()
    parser.add_argument('--scenario-output',type=Path,action='append',help='verified three-process simulator directory, repeat per scenario')
    parser.add_argument('--windows-output',type=Path,help='supplemental Windows Server CI metadata and archive, no platform credit')
    parser.add_argument('--derived-dir',type=Path,help='fresh directory inside repo for scenario proofs and manifest')
    inputs.add_argument('--manifest',type=Path)
    inputs.add_argument('--runner-output',type=Path,action='append',help='completed mobile output containing acceptance sidecars; repeat for another platform')
    parser.add_argument('--output',type=Path,required=True,help='new JSON file; never overwritten')
    parser.add_argument('--defer-physical',action='store_true',help='label absent physical cases deferred; never waives them')
    args=parser.parse_args()
    if bool(args.scenario_output)!=bool(args.derived_dir) or (args.manifest and args.scenario_output):
        parser.error('--scenario-output requires --derived-dir and cannot use --manifest')
    if not (args.scenario_output or args.runner_output or args.manifest or args.windows_output):
        parser.error('an evidence input is required')
    if args.output.exists() or args.output.is_symlink():
        print('output_not_created; existing files are preserved',file=sys.stderr)
        return 1
    try:
        if args.scenario_output:
            from integration.native_scenarios import collect
            manifest=collect(args.repo,args.source,args.runner_output,args.scenario_output,args.derived_dir)
        elif args.runner_output:
            from integration.native_runner_adapter import collect_mobile_exports
            manifest=collect_mobile_exports(args.repo,args.runner_output,args.source)
        elif args.manifest:
            manifest=read_json(args.manifest)
        else:
            manifest=dict(schema='native_acceptance_input_v1',source_commit=args.source,backend_source_commit=args.source)
        report=assess(args.repo,manifest,args.source,defer_physical=args.defer_physical)
        if args.windows_output:
            from integration.native_windows_scope import check_windows
            report['windows_server_scope']=check_windows(args.repo,args.windows_output,args.source)
    except (OSError,ValueError,KeyError,TypeError,IndexError,AttributeError,subprocess.SubprocessError,
            struct.error,zipfile.BadZipFile,NotImplementedError) as exc:
        report={'schema':'native_acceptance_results_v1','status':'invalid','four_platform_complete':False,'customer_acceptance':False,'production_acceptance':False,'reason':'input_json_invalid'}
        if isinstance(exc,EvidenceError) and (args.scenario_output or args.windows_output):
            report['reason']=str(exc)
    try:
        with args.output.open('x',encoding='utf-8') as stream:
            json.dump(report,stream,ensure_ascii=False,indent=2);stream.write('\n')
    except OSError:
        print('output_not_created; existing files are preserved',file=sys.stderr)
        return 1
    print(json.dumps({'status':report['status'],'four_platform_complete':report['four_platform_complete'],'mode':'offline_evidence_contract_check_only'}))
    return 0 if report['status']=='passed' else 2 if report['status']=='incomplete' else 1


if __name__=='__main__':
    raise SystemExit(main())
