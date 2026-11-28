import type { PageLoad } from './$types';

// The new page reads no data. The Go API checks the values of each write.
export const load: PageLoad = () => {};
