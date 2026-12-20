#!/usr/bin/env python3
"""Synthetic AWS HTTP fixture for app setup tests. Never reads real credentials."""
import argparse
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import signal
import threading
from urllib.parse import parse_qs, urlsplit


class MockAWS:
    def __init__(self, directory, gallery=False):
        self.root = Path(directory)
        self.root.mkdir(parents=True, exist_ok=True)
        self.state = {"creates": [], "writes": [], "wrong_profile": False}
        self.backup_days = 0
        self.has_role = not gallery
        self.state_file = self.root / "aws-state.json"
        self.state_file.write_text(json.dumps(self.state))
        credentials = self.root / "credentials"
        credentials.write_text('[default]\naws_access_key_id=DEFAULTTEST\naws_secret_access_key=synthetic-default-secret\n[wrong]\naws_access_key_id=WRONGTEST\naws_secret_access_key=synthetic-wrong-secret\n')
        credentials.chmod(0o600)
        config = self.root / "config"
        config.write_text('[default]\nregion=us-east-1\n[profile wrong]\nregion=us-east-1\n')
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def respond(self, body='', code=200, headers=None):
                self.send_response(code)
                self.send_header('Content-Length', str(len(body.encode())))
                for key, value in (headers or {}).items():
                    self.send_header(key, value)
                self.end_headers()
                if self.command != 'HEAD':
                    self.wfile.write(body.encode())

            def do_POST(self):
                raw = self.rfile.read(int(self.headers.get('Content-Length', 0)))
                target = self.headers.get('X-Amz-Target', '')
                headers = {'Content-Type': 'application/x-amz-json-1.0'}
                if any(action in raw for action in (b'Action=GetRole', b'Action=CreateRole', b'Action=AttachRolePolicy')):
                    params = parse_qs(raw.decode())
                    action, role = params['Action'][0], params['RoleName'][0]
                    if role == 'restricted':
                        self.respond('<ErrorResponse><Error><Code>AccessDenied</Code></Error></ErrorResponse>', code=403)
                        return
                    if role != 'AWSBackupDefaultServiceRole' or (action == 'GetRole' and not fixture.has_role):
                        self.respond('<ErrorResponse><Error><Code>NoSuchEntity</Code></Error></ErrorResponse>', code=404)
                        return
                    if action == 'CreateRole':
                        fixture.has_role = True
                    if action != 'GetRole':
                        fixture.state.setdefault('iam', []).append(params)
                        fixture.state_file.write_text(json.dumps(fixture.state))
                    if action == 'AttachRolePolicy':
                        self.respond('<AttachRolePolicyResponse/>')
                        return
                    self.respond(f'<{action}Response xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><{action}Result>'
                                 f'<Role><RoleId>role-id</RoleId><RoleName>{role}</RoleName><Arn>arn:aws:iam::123456789012:role/service-role/{role}</Arn>'
                                 f'</Role></{action}Result></{action}Response>')
                    return
                if target.endswith('CreateBackup'):
                    self.respond(json.dumps({'BackupDetails': {'BackupStatus': 'CREATING',
                        'BackupArn': 'synthetic-arn-' + json.loads(raw)['BackupName']}}), headers=headers)
                    return
                if target.endswith('DescribeContinuousBackups'):
                    pitr = {'PointInTimeRecoveryStatus': 'ENABLED' if fixture.backup_days else 'DISABLED'}
                    if fixture.backup_days:
                        pitr['RecoveryPeriodInDays'] = fixture.backup_days
                    self.respond(json.dumps({'ContinuousBackupsDescription': {
                        'ContinuousBackupsStatus': 'ENABLED', 'PointInTimeRecoveryDescription': pitr}}), headers=headers)
                    return
                if target.endswith('UpdateContinuousBackups'):
                    spec = json.loads(raw)['PointInTimeRecoverySpecification']
                    if spec['PointInTimeRecoveryEnabled']:
                        fixture.backup_days = spec['RecoveryPeriodInDays']
                    self.respond('{}', headers=headers)
                    return
                if target.endswith('DescribeTable'):
                    keys = [{'AttributeName': 'PK', 'KeyType': 'HASH'}, {'AttributeName': 'SK', 'KeyType': 'RANGE'}]
                    attrs = [{'AttributeName': k['AttributeName'], 'AttributeType': 'S'} for k in keys]
                    table = {'TableStatus': 'ACTIVE', 'KeySchema': keys, 'AttributeDefinitions': attrs}
                    if gallery:
                        browse = [dict(k, AttributeName='browse' + k['AttributeName']) for k in keys]
                        attrs.extend({'AttributeName': k['AttributeName'], 'AttributeType': 'S'} for k in browse)
                        table['GlobalSecondaryIndexes'] = [{'IndexName': 'Browse', 'IndexStatus': 'ACTIVE',
                            'KeySchema': browse, 'Projection': {'ProjectionType': 'KEYS_ONLY'}}]
                    self.respond(json.dumps({'Table': table}), headers=headers)
                    return
                if target.endswith('GetItem'):
                    key = json.loads(raw)['Key']
                    item = dict(key, schemaVersion={'N': '2'}, catalogId={'S': 'synthetic'}, state={'S': 'ready'},
                                sequence={'N': '0'}, generation={'N': '1'})
                    self.respond(json.dumps({'Item': item} if gallery and key['SK']['S'] == 'CONTROL' else {}), headers=headers)
                    return
                self.respond('<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:iam::123456789012:user/synthetic</Arn><Account>123456789012</Account><UserId>synthetic</UserId></GetCallerIdentityResult></GetCallerIdentityResponse>')

            def do_HEAD(self):
                bucket = urlsplit(self.path).path.strip('/')
                exists = bucket in fixture.state['creates']
                self.respond(code=200 if exists else 404, headers={'x-amz-bucket-region': 'us-east-1'})

            def do_PUT(self):
                self.rfile.read(int(self.headers.get('Content-Length', 0)))
                parsed = urlsplit(self.path)
                operation = parsed.query.rstrip('=')
                bucket = parsed.path.strip('/')
                if 'DEFAULTTEST' not in self.headers.get('Authorization', ''):
                    fixture.state['wrong_profile'] = True
                fixture.state['writes'].append({'bucket': bucket, 'operation': operation})
                if not operation:
                    fixture.state['creates'].append(bucket)
                temporary = fixture.state_file.with_suffix('.tmp')
                temporary.write_text(json.dumps(fixture.state))
                temporary.replace(fixture.state_file)
                self.respond()

            def do_GET(self):
                parsed = urlsplit(self.path)
                bucket = parsed.path.strip('/')
                if parsed.path.endswith('/configuration/thumbnails.json'):
                    self.respond('<Error><Code>NoSuchKey</Code></Error>', code=404)
                    return
                responses = {
                    'publicAccessBlock': '<PublicAccessBlockConfiguration><BlockPublicAcls>true</BlockPublicAcls><IgnorePublicAcls>true</IgnorePublicAcls><BlockPublicPolicy>true</BlockPublicPolicy><RestrictPublicBuckets>true</RestrictPublicBuckets></PublicAccessBlockConfiguration>',
                    'ownershipControls': '<OwnershipControls><Rule><ObjectOwnership>BucketOwnerEnforced</ObjectOwnership></Rule></OwnershipControls>',
                    'encryption': '<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>AES256</SSEAlgorithm></ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>',
                    'versioning': '<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>',
                    'lifecycle': '<LifecycleConfiguration><Rule><ID>cleanup</ID><Status>Enabled</Status><Filter/><AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload></Rule></LifecycleConfiguration>',
                    'policy': json.dumps({'Statement': [{'Effect': 'Deny', 'Principal': '*', 'Action': 's3:*', 'Resource': [f'arn:aws:s3:::{bucket}', f'arn:aws:s3:::{bucket}/*'], 'Condition': {'Bool': {'aws:SecureTransport': 'false', 'aws:PrincipalIsAWSService': 'false'}}}]}),
                }
                body = responses.get(parsed.query.rstrip('='))
                self.respond(body or '', code=200 if body else 400)

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        url = f'http://127.0.0.1:{self.server.server_port}'
        self.env = {'AWS_CONFIG_FILE': str(config), 'AWS_SHARED_CREDENTIALS_FILE': str(credentials),
                    'AWS_PROFILE': 'wrong', 'AWS_DEFAULT_PROFILE': 'wrong',
                    'AWS_ACCESS_KEY_ID': 'ENVTEST', 'AWS_SECRET_ACCESS_KEY': 'synthetic-env-secret',
                    'AWS_SESSION_TOKEN': '', 'AWS_EC2_METADATA_DISABLED': 'true',
                    'AWS_ENDPOINT_URL': url, 'AWS_ENDPOINT_URL_S3': url, 'AWS_ENDPOINT_URL_STS': url, 'AWS_ENDPOINT_URL_IAM': url, 'AWS_ENDPOINT_URL_DYNAMODB': url}
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *_):
        self.server.shutdown()
        self.thread.join()
        self.server.server_close()


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', metavar='DIRECTORY', help='test-owned directory for synthetic profiles and request state')
    parser.add_argument('--gallery', action='store_true')
    args = parser.parse_args()
    with MockAWS(args.directory, gallery=args.gallery) as mock:
        print(json.dumps({'env': mock.env, 'state': str(mock.state_file)}), flush=True)
        stopped = threading.Event()
        signal.signal(signal.SIGTERM, lambda *_: stopped.set())
        signal.signal(signal.SIGINT, lambda *_: stopped.set())
        stopped.wait()
