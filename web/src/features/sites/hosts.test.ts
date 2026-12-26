import { describe, expect, it } from 'vitest'

import { isLoopback, isPrivateHost, missingTwins, parseHosts, twinHost } from './hosts'

describe('parseHosts', () => {
  it('strips scheme and path and drops doubled entries', () => {
    expect(parseHosts(' https://Example.com/a, example.com , docs.example.com,,')).toEqual(['Example.com', 'docs.example.com'])
  })
})

describe('twinHost', () => {
  it('adds or removes www.', () => {
    expect(twinHost('Example.com')).toBe('www.example.com')
    expect(twinHost('www.example.co.uk')).toBe('example.co.uk')
  })

  it.each(['localhost', 'shop.localhost', '127.0.0.1', '[::1]', '::1', '*.example.com', 'wiki', 'www.com', 'example.com:8080', 'example.com.', ''])('has none for %s', (host) => {
    expect(twinHost(host)).toBeUndefined()
  })
})

describe('missingTwins', () => {
  it('leaves out hosts that are typed or covered by a wildcard', () => {
    expect(missingTwins(['example.com', 'www.example.com'])).toEqual([])
    expect(missingTwins(['example.com', '*.example.com'])).toEqual([])
    // The wildcard does not accept the bare domain.
    expect(missingTwins(['www.example.com', '*.example.com'])).toEqual(['example.com'])
    expect(missingTwins(['a.example', 'www.b.example'])).toEqual(['www.a.example', 'b.example'])
  })
})

describe('isLoopback', () => {
  it.each(['localhost', 'LOCALHOST:8787', 'shop.localhost', '*.localhost', '127.0.0.1:8787', '[::1]:8787', '0.0.0.0'])('is true for %s', (host) => {
    expect(isLoopback(host)).toBe(true)
  })

  it.each(['example.com', 'localhost.example.com', '192.168.1.5', '127.example.com', ''])('is false for %s', (host) => {
    expect(isLoopback(host)).toBe(false)
  })
})

describe('isPrivateHost', () => {
  it.each(['10.0.0.7:8787', '172.16.0.1', '172.31.255.1', '192.168.1.5', 'nas', 'NAS:8787', '[fd12:3456::1]:8787', '[fe80::1]'])('is true for %s', (host) => {
    expect(isPrivateHost(host)).toBe(true)
  })

  it.each(['example.com', '172.15.0.1', '172.32.0.1', '192.169.1.5', '11.0.0.1', '10.example.com', '10.0.0.example', '[2001:db8::1]:8787', 'localhost:8787', '127.0.0.1', '*', '*.example.com', ''])('is false for %s', (host) => {
    expect(isPrivateHost(host)).toBe(false)
  })
})
