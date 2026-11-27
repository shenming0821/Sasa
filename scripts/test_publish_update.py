from contextlib import ExitStack
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import publish_update as publisher


class GitHubPublicationTests(unittest.TestCase):
    build = '20261127T072002Z-776b04cd8c-e74990'
    source = 'a' * 40
    manifest_name = 'latest-arm64.json'
    image_name = f'Sasa-arm64-{build}.dmg'

    def setUp(self):
        resources = ExitStack()
        self.addCleanup(resources.close)
        root = Path(resources.enter_context(tempfile.TemporaryDirectory()))
        app = root / 'Sasa.app'
        identity = app / publisher.IDENTITY
        identity.parent.mkdir(parents=True)
        publisher.write_json(identity, {
            'channel': 'stable', 'buildID': self.build, 'sourceVersion': self.source,
            'updateFeed': publisher.GITHUB_UPDATE_FEED,
        })
        self.release = None
        self.fail_upload = False
        self.events = []
        self.manifest = None
        resources.enter_context(patch.multiple(
            publisher, DEFAULT_APP=app, BIN=root / 'bin', github_api=self.api,
            public_manifest=self.read_manifest, publish=self.package, run=self.run_command,
        ))
        resources.enter_context(patch.object(publisher.shutil, 'which', return_value='/usr/local/bin/gh'))

    def package(self, build, directory, notary_profile=None):
        directory.mkdir(parents=True, exist_ok=True)
        image = directory / self.image_name
        image.write_bytes(b'signed image')
        self.manifest = {'buildID': build, 'sha256': publisher.digest_file(image)}
        (directory / self.manifest_name).write_text(json.dumps(self.manifest))

    def read_manifest(self, url):
        if self.release and not self.release['draft']:
            return self.manifest
        return None

    def api(self, endpoint, *args):
        if endpoint == '':
            return {'visibility': 'public'}
        if endpoint == 'releases?per_page=100':
            return [[self.release]] if self.release else [[]]
        if endpoint == f'commits/{self.source}':
            return {'sha': self.source}
        if endpoint == 'releases':
            self.assertIn('draft=true', args)
            self.events.append('create draft')
            self.release = {'id': 123, 'draft': True, 'assets': [], 'tag_name': f'sasa-{self.build}',
                            'target_commitish': self.source, 'html_url': 'https://example.test/release'}
        elif endpoint == 'releases/123':
            if 'PATCH' in args:
                self.assertIn('make_latest=true', args)
                self.assertEqual(len(self.release['assets']), 2)
                self.events.append('publish')
                self.release['draft'] = False
        else:
            self.fail(f'unexpected API call: {endpoint} {args}')
        return self.release

    def run_command(self, *args, **kwargs):
        if args[0] == 'lipo':
            return subprocess.CompletedProcess(args, 0, stdout='arm64\n')
        self.assertEqual(args[:3], ('gh', 'release', 'upload'))
        self.assertTrue(self.release['draft'])
        path = args[4]
        if self.fail_upload and path.name == self.manifest_name:
            raise subprocess.CalledProcessError(1, args)
        self.events.append(f'upload {path.name}')
        self.release['assets'].append({'name': path.name, 'state': 'uploaded', 'digest': 'sha256:' + publisher.digest_file(path)})

    def test_retry_uploads_only_missing_assets_and_publishes_last(self):
        self.fail_upload = True
        with self.assertRaises(subprocess.CalledProcessError):
            publisher.publish_github(self.build)
        self.assertTrue(self.release['draft'])
        self.assertEqual(self.events, ['create draft', f'upload {self.image_name}'])
        self.fail_upload = False
        publisher.publish_github(self.build)
        publisher.publish_github(self.build)
        self.assertEqual(self.events, ['create draft', f'upload {self.image_name}', f'upload {self.manifest_name}', 'publish'])

    def test_refuses_to_publish_assets_with_unexpected_digest(self):
        self.fail_upload = True
        with self.assertRaises(subprocess.CalledProcessError):
            publisher.publish_github(self.build)
        self.release['assets'][0]['digest'] = 'sha256:' + '0' * 64
        self.fail_upload = False
        with self.assertRaisesRegex(RuntimeError, '附件与本地构建不一致'):
            publisher.publish_github(self.build)
        self.assertTrue(self.release['draft'])
