<?php

$handle = curl_init('http://127.0.0.1:3030/fetch');
if ($handle === false) {
    throw new RuntimeException('Cannot initialize HTTP client');
}
curl_setopt_array($handle, [
    CURLOPT_POST => true,
    CURLOPT_HTTPHEADER => ['Content-Type: application/json'],
    CURLOPT_POSTFIELDS => json_encode([
        'mode' => 'plain',
        'body_encoding' => 'base64',
        'request' => [
            'url' => 'https://files.example.invalid/photo',
            'headers' => ['User-Agent' => 'MediaReader/1.0', 'Accept' => 'application/octet-stream'],
        ],
    ], JSON_THROW_ON_ERROR),
    CURLOPT_RETURNTRANSFER => true,
    CURLOPT_FOLLOWLOCATION => false,
    CURLOPT_TIMEOUT => 30,
]);
$response = curl_exec($handle);
$serviceStatus = curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
if ($response === false || $serviceStatus !== 200) {
    throw new RuntimeException('Fetch service failed: HTTP ' . $serviceStatus);
}
$result = json_decode($response, true, 512, JSON_THROW_ON_ERROR);
if (!is_array($result) || !is_int($result['status'] ?? null)
    || $result['status'] < 200 || $result['status'] >= 300
    || ($result['body_encoding'] ?? null) !== 'base64'
    || !is_string($result['body'] ?? null)) {
    throw new RuntimeException('Target failed or response encoding is invalid');
}
$bytes = base64_decode($result['body'], true);
if ($bytes === false || base64_encode($bytes) !== $result['body']) {
    throw new RuntimeException('Invalid base64 response');
}
if (file_put_contents('download.bin', $bytes) !== strlen($bytes)) {
    throw new RuntimeException('Cannot write download');
}
