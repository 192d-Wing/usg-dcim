/** Where an asset sits in a rack; null rack_position_u means not placed. */
export type RackPlace = {
  id: string;
  rack_position_u: number | null;
  rack_units: number;
  face?: 'front' | 'rear';
  mount?: 'rack' | 'vertical-left' | 'vertical-right';
};

/** An asset at a site the user may not see: the API gives only its place. */
export type RestrictedAsset = RackPlace & { restricted: true };

export const RESTRICTED_LABEL = 'In use (another site)';

export const rackAssetLabel = (a: RestrictedAsset | { restricted?: false; name: string }) =>
  a.restricted ? RESTRICTED_LABEL : a.name;
