<?php
declare(strict_types=1);

/**
 * Online cluster node map for a 3-node NeoCDN deployment.
 *
 * Required env:
 *   NEOCDN_NODE_A_HOST NEOCDN_NODE_B_HOST NEOCDN_NODE_C_HOST   (IP or hostname of the api/serve ports)
 *   NEOCDN_ACCESS_KEY NEOCDN_SECRET_KEY
 *
 * Optional env:
 *   NEOCDN_NODE_A_URL NEOCDN_NODE_B_URL NEOCDN_NODE_C_URL      (public CDN base, e.g. https://cdn-a.example.com)
 *   NEOCDN_API_PORT=4001 NEOCDN_SERVE_PORT=4002
 *   NEOCDN_BUCKET NEOCDN_REGION NEOCDN_OBJECT_PREFIX
 *   NEOCDN_WAIT_SECONDS NEOCDN_POLL_MS
 */

const NODE_A = 'node-a';
const NODE_B = 'node-b';
const NODE_C = 'node-c';

function onlineRequireEnv(string $name): string
{
    $v = getenv($name);
    if ($v === false || trim($v) === '') {
        fwrite(STDERR, "Missing required env: {$name} (see online-test/README.md)\n");
        exit(1);
    }
    return trim($v);
}

function onlineDefaultNodes(): array
{
    $api = (int)(getenv('NEOCDN_API_PORT') ?: '4001');
    $serve = (int)(getenv('NEOCDN_SERVE_PORT') ?: '4002');

    $nodes = [];
    foreach ([NODE_A => 'A', NODE_B => 'B', NODE_C => 'C'] as $name => $suffix) {
        $node = [
            'host' => onlineRequireEnv("NEOCDN_NODE_{$suffix}_HOST"),
            'api' => $api,
            'serve' => $serve,
        ];
        $url = getenv("NEOCDN_NODE_{$suffix}_URL");
        if ($url !== false && trim($url) !== '') {
            $node['serve_url'] = rtrim(trim($url), '/');
            $node['serve_host'] = (string)parse_url($node['serve_url'], PHP_URL_HOST);
        }
        $nodes[$name] = $node;
    }
    return $nodes;
}

function onlineContext(?array $nodes = null): array
{
    return [
        'nodes' => $nodes ?? onlineDefaultNodes(),
        'access_key' => onlineRequireEnv('NEOCDN_ACCESS_KEY'),
        'secret_key' => onlineRequireEnv('NEOCDN_SECRET_KEY'),
        'bucket' => getenv('NEOCDN_BUCKET') ?: 'mybucket',
        'region' => getenv('NEOCDN_REGION') ?: 'us-east-1',
        // Match server strip_prefixes → public path under serve base /
        'object_prefix' => getenv('NEOCDN_OBJECT_PREFIX') !== false
            ? (string)getenv('NEOCDN_OBJECT_PREFIX')
            : 'wp-content/uploads/',
        'wait_seconds' => max(5, (int)(getenv('NEOCDN_WAIT_SECONDS') ?: '60')),
        'poll_ms' => max(200, (int)(getenv('NEOCDN_POLL_MS') ?: '1000')),
    ];
}
