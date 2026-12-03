import { describe, expect, test } from 'vitest'

import { buildSample } from '../lib/api-samples'
import { getSampleEndpointTypes } from '../lib/model-helpers'
import {
  buildVideoSample,
  type VideoSampleContext,
  type VideoSampleLang,
} from '../lib/video-api-sample'

const sampleContext: VideoSampleContext = {
  baseUrl: 'https://ailili.chat',
  apiKeyEnv: 'NEW_API_KEY',
  modelName: 'seedance-2.5',
  endpointType: 'openai-video',
  endpointPath: '/v1/videos',
}

describe('video API code samples', () => {
  test.each([
    ['veo-3.1', { seconds: 8, size: '720p' }],
    ['veo-3.1-i2v', { seconds: 8, input_reference: '<PUBLIC_IMAGE_URL>' }],
    ['MiniMax-H3', { seconds: 5, size: '768P' }],
    ['Minimax-H3-768p-933-15s', { seconds: 15, size: '768P' }],
    ['muse-video-60s', { seconds: 60 }],
    ['grok-imagine-video-billing-480p', { seconds: 5, resolution: '480p' }],
    ['sora-2', { seconds: 4, size: '1280x720' }],
    ['wan3.0-video', { seconds: 5, resolution: '720P' }],
    ['seedance-2.5', { seconds: 5, resolution: '720p' }],
  ] as const)(
    'uses model-appropriate parameters for %s',
    (modelName, expected) => {
      const sample = buildVideoSample('curl', { ...sampleContext, modelName })
      const body = JSON.parse(sample.match(/-d '([\s\S]*?)'/)?.[1] || '{}')
      expect(body).toMatchObject({ model: modelName, ...expected })
      if (modelName.startsWith('muse') || modelName.startsWith('grok')) {
        expect(body).not.toHaveProperty('size')
      }
    }
  )

  test('generates a cURL polling loop compatible with zsh', () => {
    const sample = buildVideoSample('curl', sampleContext)
    // `status` is read-only in zsh; assigning it makes copy-pasted samples fail.
    expect(sample).not.toMatch(/\n\s*status=/)
    expect(sample).toContain('case "$task_status" in')
  })

  test.each<VideoSampleLang>(['curl', 'python', 'typescript', 'javascript'])(
    'polls the video task to a terminal status in the %s sample',
    (lang) => {
      const sample = buildVideoSample(lang, sampleContext)

      expect(sample).toContain('/v1/videos')
      expect(sample).toContain('completed')
      expect(sample).toContain('failed')
      expect(sample).toContain('120')
      expect(sample).toContain('5')
    }
  )
})

describe('model-specific API code samples', () => {
  test.each([
    ['veo-3.1', ['openai', 'openai-video'], ['openai-video']],
    ['text-embedding-3-large', ['openai', 'embeddings'], ['embeddings']],
    ['suno_music', ['openai', 'suno-music'], ['suno-music']],
    ['NanoBananaPro', ['openai', 'image-generation'], ['image-generation']],
    ['nano-banana-pro', ['gemini', 'openai'], ['gemini']],
    [
      'gpt-image-2',
      ['image-generation', 'openai', 'anthropic'],
      ['image-generation'],
    ],
    ['claude-opus-5-5', ['anthropic', 'openai'], ['anthropic', 'openai']],
    ['gpt-6-sol', ['openai'], ['openai']],
    ['unknown', [], []],
  ])('selects appropriate sample protocols for %s', (name, types, expected) => {
    expect(
      getSampleEndpointTypes({
        model_name: name as string,
        supported_endpoint_types: types as string[],
      })
    ).toEqual(expected)
  })

  test.each<VideoSampleLang>(['curl', 'python', 'typescript', 'javascript'])(
    'uses the configured gateway and image parameters for Gemini in %s',
    (lang) => {
      const sample = buildSample(lang, 'gemini', {
        ...sampleContext,
        modelName: 'nano-banana-pro',
        endpointType: 'gemini',
        endpointPath: '/v1beta/models/nano-banana-pro:generateContent',
      })
      expect(sample).toContain(
        'https://ailili.chat/v1beta/models/nano-banana-pro:generateContent'
      )
      expect(sample).toContain('imageSize')
      expect(sample).toContain('4K')
      expect(sample).toContain('aspectRatio')
      expect(sample).toContain('16:9')
      expect(sample).toContain('x-goog-api-key')
      expect(sample).not.toContain('?key=')
      expect(sample).not.toContain('quantum entanglement')
    }
  )

  test('keeps text Gemini requests free of image-only parameters', () => {
    const sample = buildSample('curl', 'gemini', {
      ...sampleContext,
      modelName: 'gemini-4-argon',
      endpointType: 'gemini',
      endpointPath: '/v1beta/models/gemini-4-argon:generateContent',
    })
    expect(sample).toContain('quantum entanglement')
    expect(sample).not.toContain('imageConfig')
  })

  test.each<VideoSampleLang>(['curl', 'python', 'typescript', 'javascript'])(
    'submits and polls a native Suno task in %s without chat fields',
    (lang) => {
      const sample = buildSample(lang, 'suno-music', {
        ...sampleContext,
        modelName: 'suno_music',
        endpointType: 'suno-music',
        endpointPath: '/suno/submit/music',
      })
      expect(sample).toContain('https://ailili.chat/suno/submit/music')
      expect(sample).toContain('/suno/fetch/')
      expect(sample).toContain('gpt_description_prompt')
      expect(sample).toContain('make_instrumental')
      expect(sample).toContain('SUCCESS')
      expect(sample).toContain('FAILURE')
      expect(sample).not.toContain('messages')
      expect(sample).not.toContain('temperature')
    }
  )
})
