import { http, isAccessLost } from './http';

/** The assets the caller may see. One that answers 403 or 404 is left out, so
 *  that it does not hide the others; any other failure rejects. */
export async function getVisibleAssets<T>(ids: string[]): Promise<T[]> {
  const found = await Promise.all(ids.map(async (id) => {
    try {
      return [(await http.get<T>(`/inventory/assets/${id}`)).data];
    } catch (err) {
      if (isAccessLost(err)) return [];
      throw err;
    }
  }));
  return found.flat() as T[];
}
