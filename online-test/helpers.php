<?php
declare(strict_types=1);

function apiBase(array $ctx, string $node): string
{
    $n = $ctx['nodes'][$node];
    return 'http://' . $n['host'] . ':' . $n['api'];
}

function serveBase(array $ctx, string $node): string
{
    $n = $ctx['nodes'][$node];
    if (!empty($n['serve_url'])) {
        return rtrim((string)$n['serve_url'], '/');
    }
    $port = $n['serve'] ?? 4002;
    return 'http://' . $n['host'] . ':' . $port;
}

function serveHostHeader(array $ctx, string $node): string
{
    $n = $ctx['nodes'][$node];
    return (string)($n['serve_host'] ?? parse_url(serveBase($ctx, $node), PHP_URL_HOST) ?: $n['host']);
}

function nodeSummary(string $name, array $n): string
{
    $api = 'http://' . $n['host'] . ':' . $n['api'];
    $serve = !empty($n['serve_url']) ? rtrim((string)$n['serve_url'], '/') : ('http://' . $n['host'] . ':' . ($n['serve'] ?? 4002));
    return sprintf('%s api=%s serve=%s', $name, $api, $serve);
}

/** Public CDN path for an S3 key after strip_prefixes (wp-content/uploads/). */
function publicPathForKey(array $ctx, string $s3Key): string
{
    $key = ltrim(str_replace('\\', '/', $s3Key), '/');
    $prefix = (string)($ctx['object_prefix'] ?? '');
    if ($prefix !== '' && str_starts_with($key, $prefix)) {
        $key = substr($key, strlen($prefix));
    }
    return '/' . ltrim($key, '/');
}

function httpRequest(string $method, string $url, array $headers, ?string $body, int $timeout): array
{
    $ch = curl_init($url);
    if ($ch === false) {
        return ['status' => 0, 'body' => '', 'headers' => [], 'error' => 'curl_init failed'];
    }
    $responseHeaders = [];
    curl_setopt_array($ch, [
        CURLOPT_CUSTOMREQUEST => strtoupper($method),
        CURLOPT_RETURNTRANSFER => true,
        CURLOPT_FOLLOWLOCATION => false,
        CURLOPT_TIMEOUT => $timeout,
        CURLOPT_HTTPHEADER => $headers,
        CURLOPT_HEADERFUNCTION => static function ($ch, $line) use (&$responseHeaders) {
            $len = strlen($line);
            $parts = explode(':', $line, 2);
            if (count($parts) === 2) {
                $responseHeaders[strtolower(trim($parts[0]))] = trim($parts[1]);
            }
            return $len;
        },
    ]);
    if ($body !== null) {
        curl_setopt($ch, CURLOPT_POSTFIELDS, $body);
    }
    if (strtoupper($method) === 'HEAD') {
        curl_setopt($ch, CURLOPT_NOBODY, true);
    }

    $respBody = curl_exec($ch);
    $errno = curl_errno($ch);
    $err = curl_error($ch);
    $status = (int)curl_getinfo($ch, CURLINFO_HTTP_CODE);
    curl_close($ch);

    if ($errno !== 0) {
        return ['status' => 0, 'body' => '', 'headers' => [], 'error' => $err];
    }
    return [
        'status' => $status,
        'body' => is_string($respBody) ? $respBody : '',
        'headers' => $responseHeaders,
        'error' => '',
    ];
}

function healthRequest(array $ctx, string $node): array
{
    $url = rtrim(apiBase($ctx, $node), '/') . '/health';
    return httpRequest('GET', $url, ['Accept: application/json'], null, 15);
}

function servePublic(array $ctx, string $node, string $path, array $extraHeaders = []): array
{
    $url = rtrim(serveBase($ctx, $node), '/') . $path;
    $headers = array_merge([
        'Accept: */*',
        'Host: ' . serveHostHeader($ctx, $node),
    ], $extraHeaders);
    // Host may be ignored by curl when URL already has host — fine for HTTPS domains.
    return httpRequest('GET', $url, $headers, null, 60);
}

function waitFor(callable $fn, int $waitSeconds, int $pollMs, string $label): void
{
    $deadline = microtime(true) + $waitSeconds;
    while (microtime(true) < $deadline) {
        if ($fn()) {
            return;
        }
        usleep($pollMs * 1000);
    }
    failNow("timeout after {$waitSeconds}s waiting for {$label}");
}

function detectMimeType(string $path): string
{
    if (function_exists('mime_content_type')) {
        $mime = mime_content_type($path);
        if (is_string($mime) && $mime !== '') {
            return $mime;
        }
    }
    $ext = strtolower(pathinfo($path, PATHINFO_EXTENSION));
    return match ($ext) {
        'jpg', 'jpeg' => 'image/jpeg',
        'png' => 'image/png',
        'gif' => 'image/gif',
        'webp' => 'image/webp',
        'txt' => 'text/plain',
        default => 'application/octet-stream',
    };
}

function assertStatus(bool $ok, string $message): void
{
    if (!$ok) {
        failNow($message);
    }
}

function banner(string $msg): void
{
    echo "\n=== {$msg} ===\n";
}

function step(string $msg): void
{
    echo "\n-> {$msg}\n";
}

function info(string $msg): void
{
    echo "   {$msg}\n";
}

function ok(string $msg): void
{
    echo "   ✅ [OK] {$msg}\n";
}

function success(string $msg): void
{
    echo "\n✅ [SUCCESS] {$msg}\n";
}

function failNow(string $msg): void
{
    fwrite(STDERR, "\n❌ [FAIL] {$msg}\n");
    exit(1);
}

function resolveUploadPath(?string $arg): ?string
{
    $candidates = [];
    $name = trim((string)$arg);
    if ($name !== '') {
        $candidates[] = basename($name);
    }
    $candidates[] = 'sample.jpg';
    $candidates[] = 'sample.jpg';

    $seen = [];
    foreach ($candidates as $candidate) {
        if (isset($seen[$candidate])) {
            continue;
        }
        $seen[$candidate] = true;
        $path = __DIR__ . DIRECTORY_SEPARATOR . $candidate;
        $real = realpath($path);
        if ($real !== false && is_file($real) && is_readable($real)) {
            return $real;
        }
    }
    return null;
}

function buildMissingFileMessage(string $requested): string
{
    $requested = trim($requested);
    if ($requested === '') {
        $requested = 'sample.jpg';
    }
    $requested = basename($requested);
    $target = __DIR__ . DIRECTORY_SEPARATOR . $requested;
    $files = array_values(array_filter(scandir(__DIR__) ?: [], static function ($f) {
        return $f !== '.' && $f !== '..' && is_file(__DIR__ . DIRECTORY_SEPARATOR . $f)
            && !str_ends_with($f, '.php') && $f !== 'README.md';
    }));
    sort($files);
    $suffix = $files === [] ? 'no sample files in online-test/' : ('files: ' . implode(', ', $files));
    return "upload file not found: {$target}. {$suffix}";
}
