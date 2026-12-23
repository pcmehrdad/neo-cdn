<?php
/**
 * Online cluster integration test for NeoCDN (3 production nodes).
 *
 * Verifies:
 *  1) Health on api ports
 *  2) S3 PUT on node-a
 *  3) S3 HEAD/GET on node-a
 *  4) Public serve sync to node-a/b/c (same bytes)
 *  5) Image transform ?w= on all nodes (if JPEG/PNG)
 *  6) Overwrite on node-b → LWW sync to a/c
 *  7) DELETE on node-c → 404 on all serve URLs
 *  8) Missing object → 404 (no peer fetch)
 *
 * Usage:
 *   php full-test.php
 *   php full-test.php sample.jpg
 *
 * Env:
 *   NEOCDN_ACCESS_KEY NEOCDN_SECRET_KEY NEOCDN_BUCKET NEOCDN_REGION
 *   NEOCDN_WAIT_SECONDS=60  NEOCDN_POLL_MS=1000
 */

declare(strict_types=1);

require_once __DIR__ . '/config.php';
require_once __DIR__ . '/helpers.php';
require_once __DIR__ . '/s3.php';

if (PHP_SAPI !== 'cli') {
    fwrite(STDERR, "Run from CLI: php full-test.php\n");
    exit(1);
}

if (!function_exists('curl_init')) {
    fwrite(STDERR, "PHP cURL extension is required.\n");
    exit(1);
}

$ctx = onlineContext();
$nodes = $ctx['nodes'];
$waitSeconds = $ctx['wait_seconds'];
$pollMs = $ctx['poll_ms'];

banner('NeoCDN Online Cluster Test');
info('Nodes: ' . implode(', ', array_map(
    static fn(string $name, array $n): string => nodeSummary($name, $n),
    array_keys($nodes),
    array_values($nodes)
)));
info('bucket=' . $ctx['bucket'] . ' region=' . $ctx['region']);

// 1) Health
step('1) Health on all nodes (api :4001)');
foreach ([NODE_A, NODE_B, NODE_C] as $name) {
    $res = healthRequest($ctx, $name);
    assertStatus($res['status'] === 200, "health {$name} expected 200, got {$res['status']}" . ($res['error'] ? " ({$res['error']})" : ''));
    ok("health {$name} = 200");
}

// 2) Upload on node-a
step('2) S3 PUT on node-a');
$uploadPath = resolveUploadPath($argv[1] ?? null);
assertStatus($uploadPath !== null, buildMissingFileMessage($argv[1] ?? 'sample.jpg'));
$fileName = basename($uploadPath);
$mime = detectMimeType($uploadPath);
$uniq = gmdate('Ymd-His') . '-' . bin2hex(random_bytes(4));
$rel = 'online-test/' . $uniq . '-' . $fileName;
$s3Key = $ctx['object_prefix'] . $rel;
$publicPath = publicPathForKey($ctx, $s3Key);
$localBytes = file_get_contents($uploadPath);
assertStatus($localBytes !== false && $localBytes !== '', 'empty upload file');

$put = s3PutFile($ctx, NODE_A, $s3Key, $uploadPath, $mime);
assertStatus(
    $put['status'] === 200 || $put['status'] === 201,
    "PUT expected 200/201, got {$put['status']}: " . substr($put['body'] ?: ($put['error'] ?? ''), 0, 200)
);
ok("PUT s3://{$ctx['bucket']}/{$s3Key}");
info("public path: {$publicPath}");

// 3) HEAD + GET via api on node-a
step('3) S3 HEAD + GET on node-a');
$head = s3HeadObject($ctx, NODE_A, $s3Key);
assertStatus($head['status'] === 200, "HEAD expected 200, got {$head['status']}");
ok('HEAD = 200');

$get = s3GetObject($ctx, NODE_A, $s3Key);
assertStatus($get['status'] === 200, "GET api expected 200, got {$get['status']}");
assertStatus($get['body'] === $localBytes, 'GET api body mismatch vs local file');
ok('GET api body matches upload');

$list = s3ListObjectsV2($ctx, NODE_A, 'online-test/');
assertStatus($list['status'] === 200, "ListObjectsV2 expected 200, got {$list['status']}");
assertStatus(str_contains($list['body'], $rel), 'ListObjectsV2 missing our key (stored key after strip_prefixes)');
ok('ListObjectsV2 contains key');

// 4) Serve sync
step('4) Wait for public serve on node-a/b/c (same bytes)');
$served = [];
waitFor(
    static function () use ($ctx, $publicPath, &$served): bool {
        $served = [];
        foreach ([NODE_A, NODE_B, NODE_C] as $name) {
            $r = servePublic($ctx, $name, $publicPath);
            if ($r['status'] !== 200) {
                return false;
            }
            $served[$name] = $r['body'];
        }
        return true;
    },
    $waitSeconds,
    $pollMs,
    'public serve sync to all nodes'
);
foreach ([NODE_A, NODE_B, NODE_C] as $name) {
    assertStatus($served[$name] === $localBytes, "serve {$name} body mismatch");
    ok("serve {$name} = 200 (bytes match)");
}

// 5) Transform (images only)
$isImage = str_starts_with($mime, 'image/');
if ($isImage) {
    step('5) Transform ?w=120 on all nodes');
    $tPath = $publicPath . '?w=120';
    foreach ([NODE_A, NODE_B, NODE_C] as $name) {
        $t = servePublic($ctx, $name, $tPath);
        assertStatus($t['status'] === 200, "transform {$name} expected 200, got {$t['status']}");
        assertStatus($t['body'] !== '' && $t['body'] !== $localBytes, "transform {$name} should return derivative bytes");
        $cache = $t['headers']['x-neocdn-cache'] ?? ($t['headers']['X-NeoCDN-Cache'] ?? '');
        ok("transform {$name} = 200" . ($cache !== '' ? " (cache={$cache})" : ''));
    }
} else {
    step('5) Transform skipped (not an image)');
    ok('n/a');
}

// 6) Overwrite on node-b (LWW)
step('6) Overwrite on node-b → wait LWW on a/c');
$overwriteBody = "neocdn-lww-overwrite-{$uniq}\n";
$ow = s3PutBytes($ctx, NODE_B, $s3Key, $overwriteBody, 'text/plain');
assertStatus($ow['status'] === 200 || $ow['status'] === 201, "overwrite PUT expected 200/201, got {$ow['status']}");
ok('overwrite PUT on node-b');

waitFor(
    static function () use ($ctx, $publicPath, $overwriteBody): bool {
        foreach ([NODE_A, NODE_B, NODE_C] as $name) {
            $r = servePublic($ctx, $name, $publicPath);
            if ($r['status'] !== 200 || $r['body'] !== $overwriteBody) {
                return false;
            }
        }
        return true;
    },
    $waitSeconds,
    $pollMs,
    'LWW overwrite sync to all nodes'
);
ok('all nodes serve overwrite body');

// 7) Delete on node-c
step('7) DELETE on node-c → wait 404 on all serve URLs');
$del = s3DeleteObject($ctx, NODE_C, $s3Key);
assertStatus(
    in_array($del['status'], [200, 204, 404], true),
    "DELETE expected 200/204/404, got {$del['status']}"
);
ok("DELETE on node-c status={$del['status']}");

waitFor(
    static function () use ($ctx, $publicPath): bool {
        foreach ([NODE_A, NODE_B, NODE_C] as $name) {
            $r = servePublic($ctx, $name, $publicPath);
            if ($r['status'] !== 404) {
                return false;
            }
        }
        return true;
    },
    $waitSeconds,
    $pollMs,
    'delete propagation (serve 404)'
);
ok('serve returns 404 on all nodes');

// 8) Cold miss
step('8) Missing object before sync → 404');
$missingPath = '/online-test/does-not-exist-' . $uniq . '.bin';
foreach ([NODE_A, NODE_B, NODE_C] as $name) {
    $r = servePublic($ctx, $name, $missingPath);
    assertStatus($r['status'] === 404, "miss {$name} expected 404, got {$r['status']}");
    ok("miss {$name} = 404");
}

success('ALL TESTS PASSED');
exit(0);
