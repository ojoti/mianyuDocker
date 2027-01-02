<?php
declare(strict_types=1);

namespace Mianyu;

final class APIError extends \RuntimeException
{
    public $status, $apiCode, $requestId, $retryable;

    public function __construct(int $status, array $data)
    {
        $this->status = $status;
        $this->apiCode = $data['error']['code'] ?? '';
        $this->requestId = $data['requestId'] ?? '';
        $this->retryable = $data['error']['retryable'] ?? false;
        parent::__construct("HTTP $status {$this->apiCode} (request {$this->requestId})");
    }
}

final class Client
{
    private $origin, $project, $form, $token, $refresh = 0;

    public function __construct(string $origin, string $project, string $clientId, string $secret)
    {
        $url = parse_url($origin);
        $local = in_array($url['host'] ?? '', ['localhost', '127.0.0.1', '[::1]'], true);
        $scheme = $url['scheme'] ?? '';
        if (empty($url['host']) || isset($url['user']) || isset($url['query']) || isset($url['fragment'])
            || preg_match('/[\x00-\x20\\\\]/', $origin) || !in_array($url['path'] ?? '', ['', '/'], true)
            || !($scheme === 'https' || ($local && $scheme === 'http')) || $clientId === '' || $secret === '') {
            throw new \InvalidArgumentException('Expected HTTPS origin (HTTP only on loopback) and credentials');
        }
        $this->origin = rtrim($origin, '/');
        $this->project = '/projects/' . self::id($project);
        $this->form = http_build_query(['grant_type' => 'client_credentials',
            'client_id' => $clientId, 'client_secret' => $secret]);
    }

    private static function id(string $id): string
    {
        if (!preg_match('/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/D', $id)) {
            throw new \InvalidArgumentException('Invalid resource ID');
        }
        return $id;
    }

    private function send(string $method, string $path, array $headers, string $body): array
    {
        $ctx = stream_context_create([
            'http' => ['method' => $method, 'header' => $headers, 'content' => $body,
                'timeout' => 20, 'follow_location' => 0, 'ignore_errors' => true],
            'ssl' => ['verify_peer' => true, 'verify_peer_name' => true],
        ]);
        $raw = @file_get_contents($this->origin . $path, false, $ctx, 0, 8 << 20);
        $response = function_exists('http_get_last_response_headers') ? http_get_last_response_headers() : $http_response_header ?? [];
        if ($raw === false || !preg_match('/^HTTP\/\S+ (\d{3})/', $response[0] ?? '', $match)) {
            throw new \RuntimeException('mianyu: transport failure');
        }
        $status = (int) $match[1];
        if ($status < 200 || $status >= 300) {
            if ($status === 401) {
                $this->refresh = 0;
            }
            $data = json_decode($raw, true);
            throw new APIError($status, is_array($data) ? $data : []);
        }
        return $status === 204 ? [] : json_decode($raw, true, 512, JSON_THROW_ON_ERROR | JSON_BIGINT_AS_STRING);
    }

    private function call(string $method, string $path, ?array $payload = null, string $key = '', int $revision = 0): array
    {
        if ($method !== 'GET' && $path !== $this->project . '/sso' && !preg_match('/^[!-~]{1,128}$/D', $key)) {
            throw new \InvalidArgumentException('Invalid or missing idempotency key');
        }
        if (time() >= $this->refresh) {
            $auth = $this->send('POST', '/oauth2/token', ['Content-Type: application/x-www-form-urlencoded'], $this->form);
            if (empty($auth['access_token']) || preg_match('/[\r\n]/', $auth['access_token'])) {
                throw new \RuntimeException('Invalid OAuth response');
            }
            $this->token = $auth['access_token'];
            $this->refresh = time() + (int) $auth['expires_in'] - 30;
        }
        $headers = ['Content-Type: application/json', 'Authorization: Bearer ' . $this->token];
        if ($key !== '') {
            $headers[] = 'Idempotency-Key: ' . $key;
        }
        if ($revision > 0) {
            $headers[] = 'If-Match: "revision-' . $revision . '"';
        }
        $body = $payload === null ? '' : json_encode((object) $payload, JSON_THROW_ON_ERROR);
        return $this->send($method, '/api/v1' . $path, $headers, $body);
    }

    public function create(array $payload, string $key): array
    {
        return $this->call('POST', $this->project . '/environments', $payload, $key);
    }

    public function environment(string $id): array
    {
        return $this->call('GET', '/environments/' . self::id($id));
    }

    public function change(string $id, string $action, array $payload, string $key, int $revision = 0): array
    {
        $path = '/environments/' . self::id($id);
        if ($action === 'delete') {
            return $this->call('DELETE', $path, null, $key);
        }
        if (in_array($action, ['start', 'stop', 'restart'], true)) {
            return $this->call('POST', "$path/actions/$action", $payload, $key);
        }
        if (!in_array($action, ['update', 'ports', 'reinstall'], true) || $revision < 1) {
            throw new \InvalidArgumentException('Unknown action or missing positive revision');
        }
        if ($action === 'update') {
            return $this->call('PATCH', $path, $payload, $key, $revision);
        }
        return $this->call('POST', "$path/actions/$action", $payload, $key, $revision);
    }

    public function operation(string $id): array
    {
        return $this->call('GET', '/operations/' . self::id($id));
    }

    public function wait(string $id, int $timeout = 600): array
    {
        $deadline = time() + $timeout;
        while (time() < $deadline) {
            $op = $this->operation($id);
            if (in_array($op['status'], ['SUCCEEDED', 'FAILED', 'CANCELED'], true)) {
                return $op;
            }
            if (!in_array($op['status'], ['QUEUED', 'RUNNING'], true)) {
                throw new \RuntimeException('Unknown operation status');
            }
            sleep(min(2, max(0, $deadline - time())));
        }
        throw new \RuntimeException('Polling timed out; query the original operation again');
    }

    public function provision(array $payload, string $key): array
    {
        return $this->call('POST', $this->project . '/orders', $payload, $key);
    }

    public function order(string $id): array
    {
        return $this->call('GET', $this->project . '/orders/' . self::id($id));
    }

    public function renew(string $id, int $days, string $key): array
    {
        if ($days < 1 || $days > 3650) {
            throw new \InvalidArgumentException('Invalid renewal days');
        }
        return $this->call('POST', $this->project . '/orders/' . self::id($id) . '/renew', ['days' => $days], $key);
    }

    public function adjust(string $id, array $change, string $key): array
    {
        return $this->call('POST', $this->project . '/orders/' . self::id($id) . '/adjust', $change, $key);
    }

    public function sso(string $user): array
    {
        return $this->call('POST', $this->project . '/sso', ['userId' => self::id($user)]);
    }
}
