import assert from 'node:assert/strict';
import { PassThrough } from 'node:stream';
import test from 'node:test';

import { forwardHttpRequest } from '../dist/viewer.js';

/** A request-shaped stream: the forwarder only reads headers, method, url and the body. */
function fakeRequest({ method = 'POST', url = '/offer', headers = {}, body = '' } = {}) {
  const req = new PassThrough();
  req.method = method;
  req.url = url;
  req.headers = headers;
  req.rawHeaders = Object.entries(headers).flatMap(([k, v]) => [k, v]);
  if (body) req.write(Buffer.from(body));
  req.end();
  return req;
}

function fakeSink() {
  const calls = { open: [], data: [], ended: [], readSocket: [] };
  let markEnded;
  const ended = new Promise((resolve) => { markEnded = resolve; });
  return {
    calls,
    ended,
    openStream(head, _socket, options) {
      calls.open.push(head.toString('latin1'));
      calls.readSocket.push(options?.readSocket);
      return 7;
    },
    sendData(_id, payload) { calls.data.push(payload.toString('latin1')); },
    endStream(id) { calls.ended.push(id); markEnded(id); },
  };
}

test('a body without content-length is buffered and framed once', async () => {
  const sink = fakeSink();
  const outcome = await new Promise((resolve) => {
    forwardHttpRequest(sink, fakeRequest({ headers: { 'transfer-encoding': 'chunked' }, body: 'SDPBODY' }), {}, resolve);
  });
  assert.equal(outcome, 'ok');
  assert.equal(sink.calls.open.length, 1);
  const head = sink.calls.open[0];
  assert.match(head, /Content-Length: 7/);
  assert.doesNotMatch(head, /transfer-encoding/i);
  // Exactly one copy of the body: the socket must not also be read.
  assert.deepEqual(sink.calls.data, ['SDPBODY']);
  assert.deepEqual(sink.calls.readSocket, [false]);
  assert.deepEqual(sink.calls.ended, [7]);
});

test('a declared content-length streams through unbuffered', async () => {
  const sink = fakeSink();
  const outcome = await new Promise((resolve) => {
    forwardHttpRequest(sink, fakeRequest({ headers: { 'content-length': '4' }, body: 'ABCD' }), {}, resolve);
  });
  assert.equal(outcome, 'ok');
  assert.equal(await sink.ended, 7);
  assert.deepEqual(sink.calls.data, ['ABCD']);
  assert.deepEqual(sink.calls.ended, [7]);
  assert.match(sink.calls.open[0], /content-length: 4/i);
  assert.deepEqual(sink.calls.readSocket, [false]);
});

test('an oversized buffered body is rejected before opening a stream', async () => {
  const sink = fakeSink();
  const outcome = await new Promise((resolve) => {
    const req = new PassThrough();
    req.method = 'POST';
    req.url = '/offer';
    req.headers = {};
    req.rawHeaders = [];
    forwardHttpRequest(sink, req, {}, resolve);
    req.write(Buffer.alloc(5 * 1024 * 1024));
    req.end();
  });
  assert.equal(outcome, 'too_large');
  assert.equal(sink.calls.open.length, 0);
});

test('an offline tunnel is reported instead of hanging', async () => {
  const sink = fakeSink();
  sink.openStream = () => null;
  const outcome = await new Promise((resolve) => {
    forwardHttpRequest(sink, fakeRequest({ headers: {}, body: 'X' }), {}, resolve);
  });
  assert.equal(outcome, 'offline');
});