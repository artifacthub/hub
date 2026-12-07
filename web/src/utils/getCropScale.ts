/**
 * Returns the scale to apply when drawing a cropped image on a canvas. The
 * device pixel ratio is used unless that would make one of the sides of the
 * canvas longer than the maximum allowed.
 *
 * @param width - Width of the crop, in CSS pixels
 * @param height - Height of the crop, in CSS pixels
 * @param pixelRatio - Device pixel ratio
 * @param maxSide - Maximum side length allowed for the canvas, in pixels
 */
const getCropScale = (width: number, height: number, pixelRatio: number, maxSide: number): number => {
  return Math.min(pixelRatio, maxSide / width, maxSide / height);
};

export default getCropScale;
