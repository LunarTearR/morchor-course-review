import { useEffect } from 'react'

type Props = {
  title: string
  description: string
  canonical?: string
  image?: string
  jsonLd?: object | object[]
  type?: 'website' | 'article'
}

const JSONLD_ID = 'seo-jsonld'

function setMeta(attr: 'name' | 'property', key: string, value: string) {
  let el = document.head.querySelector<HTMLMetaElement>(`meta[${attr}="${key}"]`)
  if (!el) {
    el = document.createElement('meta')
    el.setAttribute(attr, key)
    document.head.appendChild(el)
  }
  el.setAttribute('content', value)
}

function setLink(rel: string, href: string) {
  let el = document.head.querySelector<HTMLLinkElement>(`link[rel="${rel}"]`)
  if (!el) {
    el = document.createElement('link')
    el.setAttribute('rel', rel)
    document.head.appendChild(el)
  }
  el.setAttribute('href', href)
}

export function SEO({ title, description, canonical, image, jsonLd, type = 'article' }: Props) {
  useEffect(() => {
    const prevTitle = document.title
    document.title = title

    setMeta('name', 'description', description)
    setMeta('property', 'og:title', title)
    setMeta('property', 'og:description', description)
    setMeta('property', 'og:type', type)
    setMeta('name', 'twitter:title', title)
    setMeta('name', 'twitter:description', description)

    if (canonical) {
      setLink('canonical', canonical)
      setMeta('property', 'og:url', canonical)
    }
    if (image) {
      setMeta('property', 'og:image', image)
      setMeta('name', 'twitter:image', image)
    }

    const old = document.getElementById(JSONLD_ID)
    if (old) old.remove()
    if (jsonLd) {
      const script = document.createElement('script')
      script.type = 'application/ld+json'
      script.id = JSONLD_ID
      script.text = JSON.stringify(jsonLd)
      document.head.appendChild(script)
    }

    return () => {
      document.title = prevTitle
      const stale = document.getElementById(JSONLD_ID)
      if (stale) stale.remove()
    }
  }, [title, description, canonical, image, type, JSON.stringify(jsonLd)])

  return null
}

export function siteOrigin(): string {
  const fromEnv = (import.meta as unknown as { env?: Record<string, string> }).env?.VITE_PUBLIC_BASE_URL
  if (fromEnv) return fromEnv.replace(/\/+$/, '')
  if (typeof window !== 'undefined' && window.location?.origin) return window.location.origin
  return ''
}
