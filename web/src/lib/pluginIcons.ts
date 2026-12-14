// Whitelist of lucide icons a plugin manifest may reference in `nav.icon`.
import {
  Puzzle, Shield, ShieldCheck, Cloud, CloudUpload, RefreshCw, Clock, HardDrive, Database, FolderSync, Bug, Lock, Bell,
  Activity, Server, Package, Globe, Wifi, Camera, Music, Film, Image as ImageIcon, Book, Mail, Key, Search, Zap, Download, Archive, Folder,
} from 'lucide-vue-next'
import type { Component } from 'vue'

export const pluginIcons: Record<string, Component> = {
  puzzle: Puzzle,
  shield: Shield,
  'shield-check': ShieldCheck,
  cloud: Cloud,
  'cloud-upload': CloudUpload,
  'refresh-cw': RefreshCw,
  clock: Clock,
  'hard-drive': HardDrive,
  database: Database,
  'folder-sync': FolderSync,
  bug: Bug,
  lock: Lock,
  bell: Bell,
  activity: Activity,
  server: Server,
  package: Package,
  globe: Globe,
  wifi: Wifi,
  camera: Camera,
  music: Music,
  film: Film,
  image: ImageIcon,
  book: Book,
  mail: Mail,
  key: Key,
  search: Search,
  zap: Zap,
  download: Download,
  archive: Archive,
  folder: Folder,
}

export const FALLBACK_ICON = 'puzzle'

export const pluginIconNames: readonly string[] = Object.keys(pluginIcons)

/** True when `name` is one of the whitelisted icon names (case-insensitive). */
export function isKnownIcon(name: unknown): boolean {
  return typeof name === 'string' && Object.prototype.hasOwnProperty.call(pluginIcons, name.trim().toLowerCase())
}

/** Normalises an icon name to one from the whitelist, falling back to `puzzle`. */
export function iconName(name: unknown): string {
  if (!isKnownIcon(name)) return FALLBACK_ICON
  return (name as string).trim().toLowerCase()
}

/** The lucide component for `name`, or Puzzle for unknown or missing names. */
export function pluginIcon(name: unknown): Component {
  return pluginIcons[iconName(name)] as Component
}
