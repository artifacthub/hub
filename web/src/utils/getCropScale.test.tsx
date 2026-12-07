import getCropScale from './getCropScale';

interface Test {
  title: string;
  width: number;
  height: number;
  pixelRatio: number;
  output: number;
}

const MAX_SIDE = 640;

const tests: Test[] = [
  { title: 'uses the pixel ratio when the canvas fits', width: 200, height: 200, pixelRatio: 2, output: 2 },
  {
    title: 'uses the pixel ratio when the canvas is as large as allowed',
    width: 320,
    height: 320,
    pixelRatio: 2,
    output: 2,
  },
  { title: 'reduces the scale on high density screens', width: 400, height: 400, pixelRatio: 3, output: 1.6 },
  {
    title: 'reduces the scale when the crop is larger than allowed',
    width: 1280,
    height: 1280,
    pixelRatio: 1,
    output: 0.5,
  },
  {
    title: 'considers the longest side when the width is larger',
    width: 1280,
    height: 640,
    pixelRatio: 2,
    output: 0.5,
  },
  {
    title: 'considers the longest side when the height is larger',
    width: 640,
    height: 1280,
    pixelRatio: 2,
    output: 0.5,
  },
  { title: 'uses the pixel ratio when the crop is empty', width: 0, height: 0, pixelRatio: 2, output: 2 },
];

describe('getCropScale', () => {
  for (let i = 0; i < tests.length; i++) {
    it(tests[i].title, () => {
      const actual = getCropScale(tests[i].width, tests[i].height, tests[i].pixelRatio, MAX_SIDE);
      expect(actual).toEqual(tests[i].output);
    });
  }
});
