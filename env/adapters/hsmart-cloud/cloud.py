"""H smart mobile API as observed in its authorized OEM SDK 7.3.0.

Configuration owns credentials and the API endpoint. Requests are sent once;
encrypted responses must authenticate before their business result is read.
"""
import base64
import gzip
import hashlib
import hmac
import json
import os
import time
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
        if not config['endpoint'].startswith('https://'):
            raise ValueError('H smart credentials require an HTTPS API endpoint')

    def business_error(self, result):
        code = str(result.get('errorCode', 'invalid_response'))
        message = str(result.get('errorMsg', 'unsuccessful cloud response'))
        # Provider errors remain diagnostic without reflecting authorization.
        for secret in (self.config['signing_key'], self.config['ecode'],
                       self.config['parameters']['sid'], self.config['parameters']['chKey']):
            if secret:
                message = message.replace(secret, '[redacted]')
        return CloudError('H smart cloud ' + code + ': ' + message)

    def request(self, action, version, payload):
        params = self.config['parameters'].copy()
        params.update(a=action, v=version, time=str(int(time.time())), requestId=str(uuid.uuid4()))
        key = encryption_key(params['requestId'], self.config['signing_key'], self.config['ecode'])
        params['postData'] = encrypt_data(payload, key)
        params['sign'] = sign_request(params, self.config['signing_key'])
        request = urllib.request.Request(
            self.config['endpoint'], data=urllib.parse.urlencode(params).encode(),
            headers={'Content-Type': 'application/x-www-form-urlencoded'})
        with self.opener.open(request, timeout=self.config['timeout']) as response:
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

    def read(self):
        result = self.request('smartlife.m.device.get', '4.1', {'devId': self.config['device_id']})
        if not isinstance(result, dict):
            raise CloudError('H smart cloud device response is not an object')
        if (result.get('devId') != self.config['device_id']
                or result.get('productId') != self.config['product_id']):
            raise CloudError('H smart cloud device or product identity mismatch')
        return result

    def write(self, dp, value):
        device_id = self.config['device_id']
        return self.request('smartlife.m.device.dp.publish', '1.0', {
            'devId': device_id, 'gwId': device_id,
            'dps': json.dumps({dp: value}, separators=(',', ':')),
        })
