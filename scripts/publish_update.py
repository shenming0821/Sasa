import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from release import BIN, DEFAULT_APP, EXECUTABLE, GITHUB_REPOSITORY, GITHUB_UPDATE_FEED, IDENTITY, digest_file, inventory, locked, read_json, run, write_json

BUILD_PATTERN = r'[0-9]{8}T[0-9]{6}Z-[0-9a-f]{10}-[0-9a-f]{6}'


def publish(build_id, directory, app=DEFAULT_APP, notary_profile=None):
    releases = app.parent / '.Sasa-releases'
    with locked(releases / 'release.lock'):
        transaction = read_json(releases / 'latest.json')['transaction']
        receipt = read_json(releases / transaction / 'receipt.json')
        identity = read_json(app / IDENTITY)
        if (receipt['state'] != 'installed' or identity != receipt['identity'] or
                identity['channel'] != 'stable' or identity['buildID'] != build_id or
                not identity.get('updateFeed') or inventory(app) != receipt['installedFiles']):
            raise RuntimeError('请指定已安装、已配置更新源且与晋升回执一致的正式版构建。')
        run('codesign', '--verify', '--deep', '--strict', app)
        arch = run('lipo', '-archs', app / EXECUTABLE, capture_output=True, text=True).stdout.strip()
        if arch not in ('arm64', 'x86_64') or not re.fullmatch(BUILD_PATTERN, build_id):
            raise RuntimeError('构建标识或架构无效。')
        directory.mkdir(parents=True, exist_ok=True)
        manifest = directory / f'latest-{arch}.json'
        with locked(directory / '.publish.lock'), tempfile.TemporaryDirectory(dir=directory) as work:
            work = Path(work)
            if manifest.exists():
                previous = read_json(manifest)['buildID']
                if previous != build_id and previous[:16] >= build_id[:16]:
                    raise RuntimeError('公开版本已更新，请重新选择构建。')
            certificate = work / 'cert'
            run('codesign', '-d', '--extract-certificates=' + str(certificate), app)
            signer = hashlib.sha1((work / 'cert0').read_bytes()).hexdigest()
            name = f'Sasa-{arch}-{build_id}.dmg'
            image = directory / name
            requirement = f'=certificate leaf = H"{signer}"'
            if not image.exists():
                source = work / 'source'
                source.mkdir()
                run('/usr/bin/ditto', app, source / 'Sasa.app')
                run('hdiutil', 'create', '-quiet', '-format', 'UDZO', '-srcfolder', source, work / name)
                run('codesign', '--sign', signer, *(['--timestamp'] if notary_profile else []), work / name)
                run('codesign', '--verify', '-R', requirement, work / name)
                if notary_profile:
                    run('xcrun', 'notarytool', 'submit', work / name, '--keychain-profile', notary_profile, '--wait')
                    run('xcrun', 'stapler', 'staple', work / name)
                os.replace(work / name, image)
            run('codesign', '--verify', '-R', requirement, image)
            if notary_profile:
                run('xcrun', 'stapler', 'validate', image)
            write_json(work / 'manifest', {'buildID': build_id, 'sha256': digest_file(image)})
            (work / 'manifest').chmod(0o644)
            os.replace(work / 'manifest', manifest)
            print(f'已发布 {build_id} 到 {manifest}，客户端更新源为 {identity["updateFeed"]}')


def github_api(endpoint, *args):
    path = f'repos/{GITHUB_REPOSITORY}' + (f'/{endpoint}' if endpoint else '')
    result = run('gh', 'api', '--hostname', 'github.com', path, *args, capture_output=True, text=True)
    return json.loads(result.stdout)


def public_manifest(url):
    try:
        request = Request(url, headers={'Cache-Control': 'no-cache'})
        with urlopen(request, timeout=20) as response:
            return json.loads(response.read(4097))
    except HTTPError as error:
        if error.code == 404:
            return None
        raise


def verify_release_assets(release, expected, require_complete):
    existing = {asset['name']: asset for asset in release['assets']}
    for name, asset in existing.items():
        if name not in expected or asset['state'] != 'uploaded' or asset.get('digest') != 'sha256:' + expected[name]:
            raise RuntimeError(f'GitHub Release 中的附件与本地构建不一致：{name}')
    missing = expected.keys() - existing.keys()
    if require_complete and missing:
        raise RuntimeError(f'GitHub Release 缺少附件：{", ".join(sorted(missing))}')
    return sorted(missing)


def publish_github(build_id, notary_profile=None):
    if not re.fullmatch(BUILD_PATTERN, build_id):
        raise RuntimeError('构建标识无效。')
    if not shutil.which('gh'):
        raise RuntimeError('需要登录有仓库发布权限的 GitHub CLI（gh）。')
    if github_api('')['visibility'] != 'public':
        raise RuntimeError(f'{GITHUB_REPOSITORY} 需要是公开仓库。')
    identity = read_json(DEFAULT_APP / IDENTITY)
    if identity['buildID'] != build_id or identity.get('updateFeed') != GITHUB_UPDATE_FEED:
        raise RuntimeError(f'请先安装指定的正式版构建。包内更新源应为 {GITHUB_UPDATE_FEED}。')
    source = identity['sourceVersion']
    if not re.fullmatch(r'[0-9a-f]{40}', source):
        raise RuntimeError('正式版缺少有效的源码提交。')
    arch = run('lipo', '-archs', DEFAULT_APP / EXECUTABLE, capture_output=True, text=True).stdout.strip()
    if arch != 'arm64':
        raise RuntimeError('GitHub 更新渠道当前分发 macOS arm64 构建。')
    tag = f'sasa-{build_id}'
    manifest_name = f'latest-{arch}.json'
    image_name = f'Sasa-{arch}-{build_id}.dmg'
    manifest_url = f'{GITHUB_UPDATE_FEED}/{manifest_name}'
    cache = BIN / 'github-update'
    with locked(cache / 'publish.lock'):
        current = public_manifest(manifest_url)
        if current and current['buildID'] != build_id and current['buildID'][:16] >= build_id[:16]:
            raise RuntimeError(f'公开版本 {current["buildID"]} 已等于或晚于当前构建。')
        pages = github_api('releases?per_page=100', '--paginate', '--slurp')
        release = next((item for page in pages for item in page if item['tag_name'] == tag), None)
        directory = cache / build_id
        if release and not release['draft']:
            if current and current['buildID'] == build_id:
                committed = github_api(f'releases/{release["id"]}')
                image = next((asset for asset in committed['assets'] if asset['name'] == image_name), None)
                tagged_manifest = manifest_url.replace('/latest/download/', f'/download/{tag}/')
                if not image or image.get('digest') != 'sha256:' + current['sha256'] or public_manifest(tagged_manifest) != current:
                    raise RuntimeError('已发布的清单与安装包不一致。')
                if directory.exists():
                    shutil.rmtree(directory)
                print(f'公开版本已就绪：{build_id}，{committed["html_url"]}')
                return
            raise RuntimeError('同一构建的 GitHub Release 已发布，请先核对 GitHub 的 Latest 版本。')
        publish(build_id, directory, notary_profile=notary_profile)
        expected = {name: digest_file(directory / name) for name in (image_name, manifest_name)}
        if release is None:
            github_api(f'commits/{source}')
            release = github_api('releases', '-f', f'tag_name={tag}', '-f', f'target_commitish={source}',
                                 '-f', f'name=Sasa {build_id}', '-F', 'draft=true')
        endpoint = f'releases/{release["id"]}'
        for name in verify_release_assets(release, expected, False):
            run('gh', 'release', 'upload', tag, directory / name, '--repo', f'github.com/{GITHUB_REPOSITORY}')
        ready = github_api(endpoint)
        verify_release_assets(ready, expected, True)
        if not ready['draft'] or ready['target_commitish'] != source or public_manifest(manifest_url) != current:
            raise RuntimeError('公开版本或草稿在上传期间发生变化，请重新核对。')
        published = github_api(endpoint, '--method', 'PATCH', '-F', 'draft=false', '-f', 'make_latest=true')
        if published['draft']:
            raise RuntimeError('GitHub Release 仍是草稿。')
        if public_manifest(manifest_url) != read_json(directory / manifest_name):
            raise RuntimeError(f'GitHub 已发布 {published["html_url"]}，公开更新清单尚未核验。')
        shutil.rmtree(directory)
        print(f'已对外发布：{build_id}，{published["html_url"]}')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('build_id')
    parser.add_argument('directory', type=Path, nargs='?', help='静态站点目录。省略时发布到 GitHub Releases')
    parser.add_argument('--notary-profile', help='使用钥匙串配置提交 Apple 公证，成功后公开此版本')
    args = parser.parse_args()
    try:
        if args.directory is None:
            publish_github(args.build_id, args.notary_profile)
        else:
            publish(args.build_id, args.directory, notary_profile=args.notary_profile)
    except subprocess.CalledProcessError as error:
        parser.exit(1, f'对外发布失败：{(error.stderr or str(error)).strip()}\n')
    except (OSError, ValueError, RuntimeError) as error:
        parser.exit(1, f'对外发布失败：{error}\n')
