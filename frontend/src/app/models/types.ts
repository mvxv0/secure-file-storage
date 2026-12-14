export interface ApiResponse<T = any> {
  success: boolean;
  message?: string;
  data?: T;
  error?: string;
}

export interface User {
  id: string;
  email: string;
  firstName: string;
  lastName: string;
  role: string;
  quotaLimit: number;
  quotaUsed: number;
}

export interface Folder {
  id: string;
  name: string;
  ownerId: string;
  parentFolderId?: string | null;
  createdAt: string;
  updatedAt: string;
}

export interface FileMetadata {
  id: string;
  name: string;
  mimeType: string;
  size: number;
  ownerId: string;
  parentFolderId?: string | null;
  version: number;
  checksum?: string;
  createdAt: string;
  updatedAt: string;
}

export interface FolderContentResponse {
  currentFolderId: string | null;
  folders: Folder[];
  files?: FileMetadata[];
  quotaUsed?: number;
}

export interface NotificationItem {
  id: string;
  userId: string;
  type: string;
  resourceId: string;
  resourceName: string;
  message: string;
  isRead: boolean;
  createdAt: string;
}

export interface QuotaRequest {
  id: string;
  userId: string;
  userEmail: string;
  currentQuota: number;
  requestedQuota: number;
  reason?: string;
  status: 'PENDING' | 'APPROVED' | 'REJECTED';
  resolvedBy?: string;
  resolvedAt?: string;
  createdAt: string;
}

export interface GroupItem {
  id: string;
  name: string;
  ownerId: string;
  memberCount: number;
  createdAt: string;
}

