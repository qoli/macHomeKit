"""H smart mobile API as observed in its authorized OEM SDK 7.3.0.

Configuration owns credentials and the API endpoint. Requests are sent once;
encrypted responses must authenticate before their business result is read.
"""
import base64
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
import errno
import gzip
import hashlib
import hmac
import http.client
import json
import os
import socket
import ssl
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

from cryptography.exceptions import InvalidTag
from cryptography.hazmat.primitives.ciphers.aead import AESGCM


SIGN_FIELDS = frozenset((
    'a', 'v', 'lat', 'lon', 'lang', 'deviceId', 'appVersion', 'ttid', 'isH5',
    'h5Token', 'os', 'clientId', 'postData', 'time', 'requestId', 'et', 'n4h5',
    'sid', 'chKey', 'sp',
))


class CloudError(OSError):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # A device command must not become another HTTP request implicitly.
        return None


def transient(error):
    """Only transport/service outages can use the authorized read recovery path."""
    if isinstance(error, urllib.error.HTTPError):
        return error.code in (408, 429) or 500 <= error.code < 600
    if isinstance(error, urllib.error.URLError):
        return transient(error.reason)
    if isinstance(error, CloudError):
        return False
    if isinstance(error, ssl.SSLError):
        # EOF is a dropped connection, unlike a failed certificate or TLS policy.
        return isinstance(error, ssl.SSLEOFError)
    if isinstance(error, (TimeoutError, ConnectionError, socket.gaierror,
                          http.client.IncompleteRead, http.client.RemoteDisconnected)):
        return True
    return isinstance(error, OSError) and error.errno in (
        errno.ENETDOWN, errno.ENETUNREACH, errno.EHOSTUNREACH, errno.ECONNABORTED,
        errno.ECONNRESET, errno.ECONNREFUSED, errno.ETIMEDOUT, errno.EPIPE, errno.ENOTCONN,
    )


def retry_after(error):
    """Return a provider-requested delay, if present, without changing TLS policy."""
    if not isinstance(error, urllib.error.HTTPError) or error.headers is None:
        return None
    value = error.headers.get('Retry-After')
    if value is None:
        return None
    if value.strip().isdigit():
        return float(value.strip())
    try:
        due = parsedate_to_datetime(value)
        if due.tzinfo is None:
            due = due.replace(tzinfo=timezone.utc)
        return max(0, (due - datetime.now(timezone.utc)).total_seconds())
    except (TypeError, ValueError, OverflowError):
        return None


def sign_request(parameters, signing_key):
    parts = []
    for name in sorted(parameters):
        value = parameters[name]
        if name not in SIGN_FIELDS or value is None or value == '':
            continue
        if name == 'postData':
            digest = hashlib.md5(value.encode()).hexdigest()
            value = digest[8:16] + digest[:8] + digest[24:32] + digest[16:24]
        parts.append(name + '=' + value)
    return hmac.new(signing_key.encode(), '||'.join(parts).encode(), hashlib.sha256).hexdigest()


def encryption_key(request_id, signing_key, ecode):
    material = signing_key + '_' + ecode
    return hmac.new(request_id.encode(), material.encode(), hashlib.sha256).hexdigest()[:16].encode()


def encrypt_data(value, key):
    nonce = os.urandom(12)
    plain = json.dumps(value, separators=(',', ':'), ensure_ascii=False).encode()
    return base64.b64encode(nonce + AESGCM(key).encrypt(nonce, plain, None)).decode()


def decrypt_data(value, key):
    raw = base64.b64decode(value, validate=True)
    plain = AESGCM(key).decrypt(raw[:12], raw[12:], None)
    if plain.startswith(b'\x1f\x8b'):
        plain = gzip.decompress(plain)
    return json.loads(plain)


class Cloud:
    def __init__(self, config, opener=None):
        self.config = config
        self.opener = opener or urllib.request.build_opener(NoRedirect())
        routes = config.get('read_endpoints', [config['endpoint']])
        if not isinstance(routes, list) or not routes:
            raise ValueError('read_endpoints must be a nonempty list of authorized API endpoints')
        for endpoint in [config['endpoint'], *routes]:
            parsed = urllib.parse.urlsplit(endpoint)
            if parsed.scheme != 'https' or not parsed.hostname:
                raise ValueError('H smart credentials require an HTTPS API endpoint')
        self.endpoints = tuple(dict.fromkeys(routes))

    def redact(self, message):
        for secret in (self.config['signing_key'], self.config['ecode'],
                       self.config['parameters']['sid'], self.config['parameters']['chKey']):
            if secret:
                message = message.replace(secret, '[redacted]')
        return message

    def error_text(self, error):
        return self.redact(type(error).__name__ + ': ' + str(error))

    def business_error(self, result):
        code = str(result.get('errorCode', 'invalid_response'))
        message = str(result.get('errorMsg', 'unsuccessful cloud response'))
        # Provider errors remain diagnostic without reflecting authorization.
        return CloudError(self.redact('H smart cloud ' + code + ': ' + message))

    def request(self, action, version, payload, *, endpoint=None):
        params = self.config['parameters'].copy()
        params.update(a=action, v=version, time=str(int(time.time())), requestId=str(uuid.uuid4()))
        key = encryption_key(params['requestId'], self.config['signing_key'], self.config['ecode'])
        params['postData'] = encrypt_data(payload, key)
        params['sign'] = sign_request(params, self.config['signing_key'])
        request = urllib.request.Request(
            endpoint or self.config['endpoint'], data=urllib.parse.urlencode(params).encode(),
            headers={'Content-Type': 'application/x-www-form-urlencoded'})
        try:
            response = self.opener.open(request, timeout=self.config['timeout'])
        except urllib.error.HTTPError as error:
            # Metadata survives closing the body; recovery must not leak sockets.
            error.close()
            raise
        with response:
            envelope = json.load(response)
        if not isinstance(envelope, dict):
            raise CloudError('H smart cloud response is not an object')
        # Authentication failures can be returned before encryption is available.
        if envelope.get('success') is False:
            raise self.business_error(envelope)
        if not isinstance(envelope.get('result'), str):
            raise CloudError('H smart cloud response has no authenticated encrypted result')
        try:
            result = decrypt_data(envelope['result'], key)
        except InvalidTag as error:
            raise CloudError('H smart cloud response failed AES-GCM authentication') from error
        if not isinstance(result, dict) or result.get('success') is not True:
            raise self.business_error(result if isinstance(result, dict) else {})
        return result.get('result')

    def read(self, *, endpoint=None):
        result = self.request('smartlife.m.device.get', '4.1', {'devId': self.config['device_id']},
                              endpoint=endpoint)
        if not isinstance(result, dict):
            raise CloudError('H smart cloud device response is not an object')
        if (result.get('devId') != self.config['device_id']
                or result.get('productId') != self.config['product_id']):
            raise CloudError('H smart cloud device or product identity mismatch')
        return result

    def write(self, dp, value, *, endpoint=None):
        device_id = self.config['device_id']
        return self.request('smartlife.m.device.dp.publish', '1.0', {
            'devId': device_id, 'gwId': device_id,
            'dps': json.dumps({dp: value}, separators=(',', ':')),
        }, endpoint=endpoint)
