#!/usr/bin/env python3
"""Run the sanitized JMX against two counted loopback fixtures, never live hosts."""

import argparse
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import time
import xml.etree.ElementTree as ET


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--jmeter-home', type=Path, required=True)
    parser.add_argument('--java-home', type=Path)
    parser.add_argument('--redirect', action='store_true')
    parser.add_argument('--redirect-code', type=int, choices=[301, 302, 303, 307, 308], default=302)
    parser.add_argument('--workload-method', choices=['GET', 'POST'], default='GET')
    parser.add_argument('--missing-token', action='store_true')
    parser.add_argument('--form-edge', action='store_true')
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    repo = Path(__file__).resolve().parents[1]
    observed = []
    lock = threading.Lock()

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def record(self):
            length = int(self.headers.get('Content-Length', '0'))
            value = {'kind': self.server.kind, 'method': self.command,
                     'path': self.path, 'authorization': self.headers.get('Authorization'),
                     'host': self.headers.get('Host'), 'value': self.headers.get('X-Fixture-Value'),
                     'body': self.rfile.read(length).decode(), 'at': time.monotonic()}
            with lock:
                observed.append(value)
            return value

        def do_POST(self):
            if self.server.kind == 'workload':
                self.workload()
                return
            self.record()
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.end_headers()
            self.wfile.write(json.dumps({} if args.missing_token else {'access_token': 'fixture-token'}).encode())

        def do_GET(self):
            self.workload()

        def workload(self):
            value = self.record()
            if self.path == '/redirect':
                self.send_response(args.redirect_code)
                self.send_header('Location', '/work')
                self.end_headers()
            else:
                self.send_response(200 if value['authorization'] == 'Bearer fixture-token' else 401)
                self.end_headers()
                self.wfile.write(b'fixture')

    servers = [ThreadingHTTPServer(('127.0.0.1', 0), Handler) for _ in range(2)]
    for server, kind in zip(servers, ['setup', 'workload']):
        server.kind = kind
        threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        with tempfile.TemporaryDirectory(prefix='gometer-jmx-reference-') as scratch:
            scratch = Path(scratch)
            source = (repo / 'examples/jmx/authenticated-csv.jmx').read_text()
            if args.redirect:
                source = source.replace('name="HTTPSampler.path">/work', 'name="HTTPSampler.path">/redirect')
            if args.workload_method == 'POST':
                root = ET.fromstring(source)
                sampler = root.find('.//HTTPSamplerProxy[@testname="Application request"]')
                sampler.find('./stringProp[@name="HTTPSampler.method"]').text = 'POST'
                ET.SubElement(sampler, 'boolProp', name='HTTPSampler.postBodyRaw').text = 'true'
                arguments = sampler.find('./elementProp[@name="HTTPsampler.Arguments"]/collectionProp')
                argument = ET.SubElement(arguments, 'elementProp', name='', elementType='HTTPArgument')
                ET.SubElement(argument, 'stringProp', name='Argument.value').text = 'redirect-payload'
                ET.SubElement(argument, 'boolProp', name='HTTPArgument.always_encode').text = 'false'
                source = ET.tostring(root, encoding='unicode')
            if args.form_edge:
                root = ET.fromstring(source)
                arguments = root.find('.//elementProp[@name="HTTPsampler.Arguments"]/collectionProp')
                for name, value, encode, equals in [('q', 'a b+c%é&=*~', True, True), ('q', 'second', True, True), ('flag', '', False, False)]:
                    argument = ET.SubElement(arguments, 'elementProp', name=name, elementType='HTTPArgument')
                    for key, text in [('Argument.name', name), ('Argument.value', value), ('Argument.metadata', '=' if equals else '')]:
                        ET.SubElement(argument, 'stringProp', name=key).text = text
                    ET.SubElement(argument, 'boolProp', name='HTTPArgument.always_encode').text = str(encode).lower()
                    ET.SubElement(argument, 'boolProp', name='HTTPArgument.use_equals').text = str(equals).lower()
                source = ET.tostring(root, encoding='unicode')
            plan = scratch / 'reference.jmx'
            plan.write_text(source)
            env = dict(os.environ)
            if args.java_home:
                env['JAVA_HOME'] = str(args.java_home)
            env['JVM_ARGS'] = '-Djava.awt.headless=true -Xms128m -Xmx512m'
            command = [str(args.jmeter_home.resolve() / 'bin/jmeter'), '-n', '-t', str(plan),
                       '-j', str(scratch / 'jmeter.log'), '-l', str(scratch / 'results.jtl'),
                       '-Jjmeterengine.nongui.port=0', '-Jusers=3', '-Jiterations=2', '-Jduration=30',
                       '-Jauth_port=' + str(servers[0].server_port),
                       '-Japp_port=' + str(servers[1].server_port),
                       '-Jdataset=' + str(repo / 'examples/jmx/headerless.csv')]
            process = subprocess.run(command, cwd=scratch, env=env, capture_output=True, text=True, timeout=60)
            if process.returncode:
                raise RuntimeError(process.stdout[-2000:] + process.stderr[-2000:] + (scratch/'jmeter.log').read_text()[-2000:])
            setup = [x for x in observed if x['kind'] == 'setup']
            workload = [x for x in observed if x['path'] == '/work']
            redirects = [x for x in observed if x['path'] == '/redirect']
            version = args.jmeter_home.name.removeprefix('apache-jmeter-')
            no_follow = args.redirect and ((args.workload_method == 'POST' and args.redirect_code == 307) or (version == '5.3' and args.redirect_code == 308))
            final_count = 0 if no_follow else 6
            effective = redirects if no_follow else workload
            assert len(setup) == 1, f'Expected one setup request; observed {len(setup)}'
            assert len(workload) == final_count, f'Expected {final_count} destination requests; observed {len(workload)}'
            expected_form = 'grant_type=client_credentials'
            if args.form_edge:
                expected_form += '&q=a+b%2Bc%25%C3%A9%26%3D*%7E&q=second&flag='
            assert setup[0]['body'] == expected_form, setup[0]['body']
            assert setup[0]['authorization'] == 'Basic ZGVtbzpkZW1v'
            assert all(x['at'] > setup[0]['at'] for x in effective)
            assert all(not (x['authorization'] or '').startswith('Basic ') for x in effective)
            assert Counter(x['value'] for x in effective) == {'alpha': 2, 'beta': 2, 'gamma': 2}
            if args.redirect:
                assert len(redirects) == 6
                method = 'GET'
                assert all(x['method'] == method for x in workload), workload
            report = {'jmeter': version, 'setup_requests': len(setup), 'workload_requests': len(workload),
                      'redirect_requests': len(redirects), 'missing_token': args.missing_token,
                      'redirect_code': args.redirect_code if args.redirect else None,
                      'workload_methods': sorted(set(x['method'] for x in workload)),
                      'form': setup[0]['body'], 'bearer_values': sorted(set(x['authorization'] or '' for x in effective)),
                      'csv_values': dict(Counter(x['value'] for x in effective)),
                      'host_values': sorted(set(x['host'] for x in effective)),
                      'all_tokens_correct': all(x['authorization'] == 'Bearer fixture-token' for x in effective)}
            if args.output:
                args.output.write_text(json.dumps(report, indent=2) + '\n')
            print(json.dumps(report, indent=2))
    finally:
        for server in servers:
            server.shutdown()
            server.server_close()


if __name__ == '__main__':
    main()
