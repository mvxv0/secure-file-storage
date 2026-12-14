import { Injectable } from '@angular/core';
import { HttpClient } from '@angular/common/http';
import { Observable } from 'rxjs';
import { ApiResponse, GroupItem } from '../models/types';

@Injectable({
  providedIn: 'root'
})
export class GroupService {
  private readonly apiUrl = 'https://localhost:8080/api/groups';

  constructor(private http: HttpClient) {}

  getMyGroups(): Observable<ApiResponse<GroupItem[]>> {
    return this.http.get<ApiResponse<GroupItem[]>>(this.apiUrl);
  }

  createGroup(name: string): Observable<ApiResponse<GroupItem>> {
    return this.http.post<ApiResponse<GroupItem>>(this.apiUrl, { name });
  }
}

