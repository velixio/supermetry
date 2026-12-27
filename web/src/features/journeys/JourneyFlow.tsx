import { useState } from 'react'

import { fmt } from '@/lib/format'
import { mainJourneys } from '@/messages/mainJourneys'
import { pagesReportFunnels } from '@/messages/pagesReportFunnels'

import type { JourneyLink, JourneyNode } from './types'

type PositionedNode = JourneyNode & { key: string; label: string; exit: boolean; x: number; y: number; height: number }

const width = 960
const t = mainJourneys
const minNode = 40
const gap = 12
const pad = 24
const nodeWidth = 150

function nodeKey(step: number, path: string): string {
  return `${step}:${path}`
}

function displayPath(path: string): string {
  if (path === 'exit') return t.exit
  if (path === 'other') return t.other
  return path
}

function nodeHeights(nodes: JourneyNode[], maximum: number): number[] {
  return nodes.map((node) => Math.max(minNode, (node.visitors / maximum) * 92))
}

function flowHeight(nodes: JourneyNode[]): number {
  const maximum = Math.max(1, ...nodes.map((node) => node.visitors))
  const steps = [...new Set(nodes.map((node) => node.step))]
  const tallest = Math.max(
    0,
    ...steps.map((step) => {
      const atStep = nodes.filter((node) => node.step === step)
      return nodeHeights(atStep, maximum).reduce((sum, value) => sum + value, 0) + gap * Math.max(0, atStep.length - 1)
    }),
  )
  return Math.max(200, tallest + pad * 2)
}

function positionedNodes(nodes: JourneyNode[]): PositionedNode[] {
  const steps = [...new Set(nodes.map((node) => node.step))].sort((a, b) => a - b)
  const maximum = Math.max(1, ...nodes.map((node) => node.visitors))
  return steps.flatMap((step, stepIndex) => {
    const atStep = nodes.filter((node) => node.step === step)
    atStep.sort((a, b) => Number(a.path.toLowerCase() === 'exit') - Number(b.path.toLowerCase() === 'exit'))
    const heights = nodeHeights(atStep, maximum)
    let y = pad
    return atStep.map((node, nodeIndex) => {
      const positioned = {
        ...node,
        key: nodeKey(node.step, node.path),
        label: `${pagesReportFunnels.builder.step(node.step)}, ${displayPath(node.path)}: ${t.visitors(node.visitors, fmt.number(node.visitors))}`,
        exit: node.path.toLowerCase() === 'exit',
        x: steps.length === 1 ? (width - nodeWidth) / 2 : 24 + stepIndex * ((width - nodeWidth - 48) / (steps.length - 1)),
        y,
        height: heights[nodeIndex],
      }
      y += heights[nodeIndex] + gap
      return positioned
    })
  })
}

function positionedLinks(nodes: PositionedNode[], links: JourneyLink[]) {
  const byKey = new Map(nodes.map((node) => [node.key, node]))
  const maximum = Math.max(1, ...links.map((link) => link.visitors))
  const edges = links.flatMap((link) => {
    const from = byKey.get(nodeKey(link.from_step, link.from_path))
    const to = byKey.get(nodeKey(link.from_step + 1, link.to_path))
    if (!from || !to) return []
    const share = link.visitors / maximum
    return [{ from, to, share, width: Math.max(1, share * 26), fromY: 0, toY: 0 }]
  })

  // Use one scale at both ends, leaving room for the rounded corners.
  const sides = nodes.flatMap((node) => [
    { node, end: 'fromY' as const, paths: edges.filter((edge) => edge.from === node).sort((a, b) => a.to.y - b.to.y) },
    { node, end: 'toY' as const, paths: edges.filter((edge) => edge.to === node).sort((a, b) => a.from.y - b.from.y) },
  ]).filter(({ paths }) => paths.length > 0)
  const totalWidth = (paths: typeof edges) => paths.reduce((sum, edge) => sum + edge.width, 0)
  const scale = Math.min(1, ...sides.map(({ node, paths }) => (node.height - 12) / totalWidth(paths)))
  for (const edge of edges) edge.width *= scale
  for (const { node, end, paths } of sides) {
    const space = (node.height - 12 - totalWidth(paths)) / paths.length
    let y = node.y + 6
    for (const edge of paths) {
      edge[end] = y + (edge.width + space) / 2
      y += edge.width + space
    }
  }
  return edges
}

export function JourneyFlow({ nodes, links }: { nodes: JourneyNode[]; links: JourneyLink[] }) {
  const [hovered, setHovered] = useState<string>()
  const [focused, setFocused] = useState<string>()
  const active = hovered ?? focused
  const positioned = positionedNodes(nodes)
  const height = flowHeight(nodes)

  return (
    <section aria-label={t.results} className="min-w-0 rounded-lg bg-card p-4 text-card-foreground">
      {/* Keep the first step at the left and paths in reading order on RTL pages. */}
      <div dir="ltr" className="overflow-x-auto focus-visible:ring-2 focus-visible:ring-ring" tabIndex={0}>
        <svg
          aria-label={t.diagram}
          className="min-w-[60rem]"
          role="group"
          viewBox={`0 0 ${width} ${height}`}
        >
          {positionedLinks(positioned, links).map(({ from, to, fromY, toY, width, share }, index) => {
            const fromX = from.x + nodeWidth
            const curve = (to.x - fromX) / 2
            const connected = active === from.key || active === to.key
            const exit = from.exit || to.exit
            // Keep links subtle (formerly 25%) since boxes show counts, Journey links lists every connection and hover or focus gives full contrast.
            const opacity = exit ? 0.2 + 0.16 * share : 0.35 + 0.55 * share
            return (
              <path
                className={exit ? 'fill-none stroke-muted-foreground' : 'fill-none stroke-chart-1'}
                d={`M ${fromX} ${fromY} C ${fromX + curve} ${fromY}, ${to.x - curve} ${toY}, ${to.x} ${toY}`}
                key={`${from.key}:${to.key}:${index}`}
                strokeOpacity={active ? (connected ? 1 : 0.06) : opacity}
                strokeWidth={connected ? Math.max(2, width) : width}
              />
            )
          })}
          {positioned.map((node) => (
            <g
              key={node.key}
              aria-label={node.label}
              className="focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-foreground"
              role="group"
              tabIndex={0}
              onFocus={() => {
                setHovered(undefined)
                setFocused(node.key)
              }}
              onBlur={() => setFocused(undefined)}
              onMouseEnter={() => setHovered(node.key)}
              onMouseLeave={() => setHovered(undefined)}
            >
              <title>{node.label}</title>
              <rect
                className={node.exit ? 'fill-muted stroke-muted-foreground' : 'fill-chart-1/10 stroke-chart-1'}
                strokeWidth={active === node.key ? 3 : 1.5}
                height={node.height}
                rx="8"
                width={nodeWidth}
                x={node.x}
                y={node.y}
              />
              <text className="fill-foreground text-xs font-medium" x={node.x + 10} y={node.y + 17}>
                {displayPath(node.path).length > 18 ? `${displayPath(node.path).slice(0, 17)}…` : displayPath(node.path)}
              </text>
              <text className="fill-foreground text-xs" x={node.x + 10} y={node.y + 32}>
                {t.visitors(node.visitors, fmt.number(node.visitors))}
              </text>
            </g>
          ))}
        </svg>
      </div>
      <p className="mt-2 text-xs text-muted-foreground lg:hidden">{t.scrollHint}</p>
      <details className="mt-3 text-sm">
        <summary className="cursor-pointer rounded-sm py-2 font-medium focus-visible:ring-2 focus-visible:ring-ring">{t.links}</summary>
        <table aria-label={t.links} className="w-full table-fixed text-start [overflow-wrap:anywhere]">
          <thead>
            <tr>
              <th scope="col" className="w-1/4 py-2 text-start">{pagesReportFunnels.chart.step}</th>
              <th scope="col" className="text-start">{t.path}</th>
              <th scope="col" className="w-1/4 text-end">{t.visitorsHeading}</th>
            </tr>
          </thead>
          <tbody>
            {links.map((link, index) => (
              <tr className="border-t align-top" key={`${link.from_step}:table:${link.from_path}:${link.to_path}:${index}`}>
                <td className="py-2 tabular-nums"><bdi dir="ltr">{link.from_step} → {link.from_step + 1}</bdi></td>
                <th scope="row" className="py-2 text-start font-medium"><bdi dir="ltr">{displayPath(link.from_path)} → {displayPath(link.to_path)}</bdi></th>
                <td className="py-2 text-end tabular-nums">{link.visitors}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </details>
    </section>
  )
}
