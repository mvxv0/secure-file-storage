import { HttpInterceptorFn } from '@angular/common/http';
import { inject } from '@angular/core';
import { Router } from '@angular/router';
import { TimeoutError, catchError, throwError, timeout } from 'rxjs';

// Maksimalno vreme cekanja na odgovor sa servera na klijentskoj strani (zahtev 2.6.6 / US 07.05)
const CLIENT_REQUEST_TIMEOUT_MS = 12000;

export const authInterceptor: HttpInterceptorFn = (req, next) => {
  const router = inject(Router);
  const token = localStorage.getItem('auth_token');

  let authReq = req;
  if (token) {
    authReq = req.clone({
      setHeaders: {
        Authorization: `Bearer ${token}`
      }
    });
  }

  return next(authReq).pipe(
    timeout(CLIENT_REQUEST_TIMEOUT_MS),
    catchError(err => {
      if (err instanceof TimeoutError) {
        return throwError(() => ({
          status: 504,
          error: {
            success: false,
            error: 'Isteklo je maksimalno vreme cekanja na odgovor servera. Pokusajte ponovo kasnije.'
          }
        }));
      }
      if (err.status === 401) {
        localStorage.removeItem('auth_token');
        localStorage.removeItem('auth_user');
        router.navigate(['/auth']);
      }
      return throwError(() => err);
    })
  );
};

