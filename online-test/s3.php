<?php
declare(strict_types=1);

/**
 * Minimal path-style S3 SigV4 client (UNSIGNED-PAYLOAD) for NeoCDN api port.
 */

function s3ObjectUrl(array $ctx, string $node, string $key): string
{
    $base = rtrim(apiBase($ctx, $node), '/');
    $bucket = rawurlencode($ctx['bucket']);
    $parts = array_map('rawurlencode', explode('/', ltrim(str_replace('\\', '/', $key), '/')));
    return $base . '/' . $bucket . '/' . implode('/', $parts);
}

function s3SignedHeaders(array $ctx, string $method, string $url, array $extra = []): array
{
    $region = $ctx['region'];
    $access = $ctx['access_key'];
    $secret = $ctx['secret_key'];
    $service = 's3';

    $parsed = parse_url($url);
    $host = $parsed['host'] ?? '';
    if (!empty($parsed['port'])) {
        $host .= ':' . $parsed['port'];
    }
    $path = $parsed['path'] ?? '/';
    $query = $parsed['query'] ?? '';

    $amzDate = gmdate('Ymd\THis\Z');
    $dateStamp = gmdate('Ymd');
    $payload = 'UNSIGNED-PAYLOAD';

    $headers = array_merge([
        'Host' => $host,
        'X-Amz-Content-Sha256' => $payload,
        'X-Amz-Date' => $amzDate,
    ], $extra);

    $canon = [];
    foreach ($headers as $k => $v) {
        $canon[strtolower($k)] = trim(preg_replace('/\s+/', ' ', (string)$v));
    }
    ksort($canon);
    $canonicalHeaders = '';
    $signedKeys = [];
    foreach ($canon as $k => $v) {
        $canonicalHeaders .= $k . ':' . $v . "\n";
        $signedKeys[] = $k;
    }
    $signedHeaders = implode(';', $signedKeys);
    $canonicalQuery = s3CanonicalQuery($query);

    $canonicalRequest = implode("\n", [
        strtoupper($method),
        $path,
        $canonicalQuery,
        $canonicalHeaders,
        $signedHeaders,
        $payload,
    ]);

    $scope = $dateStamp . '/' . $region . '/' . $service . '/aws4_request';
    $stringToSign = implode("\n", [
        'AWS4-HMAC-SHA256',
        $amzDate,
        $scope,
        hash('sha256', $canonicalRequest),
    ]);

    $kDate = hash_hmac('sha256', $dateStamp, 'AWS4' . $secret, true);
    $kRegion = hash_hmac('sha256', $region, $kDate, true);
    $kService = hash_hmac('sha256', $service, $kRegion, true);
    $kSigning = hash_hmac('sha256', 'aws4_request', $kService, true);
    $signature = hash_hmac('sha256', $stringToSign, $kSigning);

    $headers['Authorization'] = sprintf(
        'AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s',
        $access,
        $scope,
        $signedHeaders,
        $signature
    );
    return $headers;
}

function s3CanonicalQuery(string $query): string
{
    if ($query === '') {
        return '';
    }
    parse_str($query, $parsed);
    ksort($parsed);
    $pairs = [];
    foreach ($parsed as $k => $v) {
        if (is_array($v)) {
            continue;
        }
        $pairs[] = rawurlencode((string)$k) . '=' . rawurlencode((string)$v);
    }
    return implode('&', $pairs);
}

function s3HeadersToCurl(array $headers): array
{
    $out = [];
    foreach ($headers as $k => $v) {
        $out[] = $k . ': ' . $v;
    }
    return $out;
}

function s3PutFile(array $ctx, string $node, string $key, string $filePath, string $contentType): array
{
    $body = file_get_contents($filePath);
    if ($body === false) {
        return ['status' => 0, 'body' => '', 'error' => 'cannot read file'];
    }
    return s3PutBytes($ctx, $node, $key, $body, $contentType);
}

function s3PutBytes(array $ctx, string $node, string $key, string $body, string $contentType): array
{
    $url = s3ObjectUrl($ctx, $node, $key);
    $headers = s3SignedHeaders($ctx, 'PUT', $url, ['Content-Type' => $contentType]);
    return httpRequest('PUT', $url, s3HeadersToCurl($headers), $body, 120);
}

function s3GetObject(array $ctx, string $node, string $key): array
{
    $url = s3ObjectUrl($ctx, $node, $key);
    $headers = s3SignedHeaders($ctx, 'GET', $url);
    return httpRequest('GET', $url, s3HeadersToCurl($headers), null, 60);
}

function s3HeadObject(array $ctx, string $node, string $key): array
{
    $url = s3ObjectUrl($ctx, $node, $key);
    $headers = s3SignedHeaders($ctx, 'HEAD', $url);
    return httpRequest('HEAD', $url, s3HeadersToCurl($headers), null, 30);
}

function s3DeleteObject(array $ctx, string $node, string $key): array
{
    $url = s3ObjectUrl($ctx, $node, $key);
    $headers = s3SignedHeaders($ctx, 'DELETE', $url);
    return httpRequest('DELETE', $url, s3HeadersToCurl($headers), null, 60);
}

function s3ListObjectsV2(array $ctx, string $node, string $prefix): array
{
    $base = rtrim(apiBase($ctx, $node), '/');
    $bucket = rawurlencode($ctx['bucket']);
    $url = $base . '/' . $bucket . '?list-type=2&prefix=' . rawurlencode($prefix);
    $headers = s3SignedHeaders($ctx, 'GET', $url);
    return httpRequest('GET', $url, s3HeadersToCurl($headers), null, 30);
}
