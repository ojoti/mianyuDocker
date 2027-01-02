<?php
declare(strict_types=1);

require __DIR__ . '/Client.php';
if (PHP_SAPI !== 'cli' || !preg_match('~^http://127\.0\.0\.1:[0-9]+$~D', $argv[1] ?? '')) {
    throw new RuntimeException('Run via the Go SDK test fixture');
}
$client = new Mianyu\Client($argv[1], 'prj_demo', 'demo', 'mock+secret&');
foreach ([
    function () use ($client) { $client->create([], ''); },
    function () use ($client) { $client->environment('../'); },
    function () { new Mianyu\Client('http://example.org', 'p', 'id', 'secret'); },
] as $invalid) {
    try {
        $invalid();
        throw new RuntimeException('Invalid input accepted');
    } catch (InvalidArgumentException $e) {
    }
}
$created = $client->create(['name' => 'demo'], 'key1');
if ($client->wait($created['operationId'])['status'] !== 'SUCCEEDED') {
    throw new RuntimeException('Unexpected result');
}
$client->change('env_1', 'update', [], 'key2', 2);
$client->renew('abc', 30, 'key3');
$client->sso('alex');
foreach (['not-found' => 404, 'redirect' => 302] as $id => $status) {
    try {
        $client->environment($id);
        throw new RuntimeException('Expected API error');
    } catch (Mianyu\APIError $e) {
        if ($e->status !== $status || ($status === 404 && $e->requestId !== 'req-404')) {
            throw $e;
        }
    }
}
