import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import type { ReactNode } from 'react';
import { createMemoryRouter, RouterProvider } from 'react-router-dom';
import { vi } from 'vitest';

const mockOutletContextData = {
  setIsLoading: jest.fn(),
};
const mockUseNavigate = jest.fn();

vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual<typeof import('react-router-dom')>('react-router-dom');
  return {
    ...actual,
    useOutletContext: () => mockOutletContextData,
    useNavigate: () => mockUseNavigate,
    useLocation: () => ({ pathname: '/', search: '', hash: '', state: null, key: 'test' }),
  };
});

vi.mock('react-router', async () => {
  const actual = await vi.importActual<typeof import('react-router')>('react-router');
  return {
    ...actual,
    useNavigate: () => mockUseNavigate,
    useOutletContext: () => mockOutletContextData,
    useLocation: () => ({ pathname: '/', search: '', hash: '', state: null, key: 'test' }),
  };
});

import { BrowserRouter as Router } from 'react-router-dom';

import API from '../../api';
import { TRACK_VIEW_DWELL_MS } from '../../hooks/useTrackView';
import { ErrorKind, Package, SearchResults } from '../../types';
import { prepareQueryString } from '../../utils/prepareQueryString';
import PackageView from './index';

vi.mock('../../api');
vi.mock('../../utils/updateMetaIndex');
vi.mock('react-apexcharts', () => ({
  default: () => <div>Chart</div>,
}));

vi.mock('react-markdown', () => ({
  default: ({ children }: { children?: ReactNode }) => {
    return <>{children}</>;
  },
}));
vi.mock('remark-gfm', () => ({
  default: () => <div />,
}));
vi.mock('rehype-github-alerts', () => ({
  rehypeGithubAlerts: () => undefined,
}));
vi.mock('../../utils/bannerDispatcher', () => ({
  getBanner: () => null,
}));

const fixedDate = new Date('2021-10-06T00:00:00Z');

const getMockPackage = (fixtureId: string): Package => {
  // eslint-disable-next-line @typescript-eslint/no-require-imports
  return require(`./__fixtures__/index/${fixtureId}.json`) as Package;
};

const getMockRelatedPackages = (fixtureId: string): SearchResults => {
  // eslint-disable-next-line @typescript-eslint/no-require-imports
  return require(`./__fixtures__/index/${fixtureId}Related.json`) as SearchResults;
};

describe('Package index', () => {
  beforeAll(() => {
    vi.useFakeTimers({
      now: fixedDate,
      toFake: ['Date'],
    });
  });

  afterEach(() => {
    jest.resetAllMocks();
  });

  afterAll(() => {
    vi.useRealTimers();
  });

  it('creates snapshot', async () => {
    const mockPackage = getMockPackage('1');
    vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

    const { asFragment } = render(
      <Router>
        <PackageView />
      </Router>
    );

    await waitFor(() => {
      expect(API.getPackage).toHaveBeenCalledTimes(1);
    });

    expect(await screen.findAllByText('Pretty name')).toHaveLength(2);
    expect(asFragment()).toMatchSnapshot();
  });

  describe('Render', () => {
    it('renders component', async () => {
      const mockPackage = getMockPackage('2');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
      vi.mocked(API).trackView.mockResolvedValue(null);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findAllByText('Pretty name')).toHaveLength(2);
    });

    it('calls track view after visible dwell', async () => {
      vi.useFakeTimers({
        now: fixedDate,
        toFake: ['Date', 'setTimeout', 'clearTimeout'],
      });
      try {
        const mockPackage = getMockPackage('19');
        vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
        vi.mocked(API).trackView.mockResolvedValue(null);

        render(
          <Router>
            <PackageView />
          </Router>
        );

        await act(async () => {
          await Promise.resolve();
          await Promise.resolve();
        });

        expect(API.getPackage).toHaveBeenCalledTimes(1);
        expect(screen.getAllByText('Pretty name')).toHaveLength(4);

        // Not called immediately before dwell completes
        expect(API.trackView).not.toHaveBeenCalled();

        act(() => {
          vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS - 1);
        });
        expect(API.trackView).not.toHaveBeenCalled();

        act(() => {
          vi.advanceTimersByTime(1);
        });
        expect(API.trackView).toHaveBeenCalledTimes(1);
        expect(API.trackView).toHaveBeenCalledWith('id', '1.0.0');
      } finally {
        vi.useFakeTimers({
          now: fixedDate,
          toFake: ['Date'],
        });
      }
    });

    it('cancels stale fetch and does not track stale package version', async () => {
      vi.useFakeTimers({
        now: fixedDate,
        toFake: ['Date', 'setTimeout', 'clearTimeout'],
      });
      try {
        let resolveFirst!: (pkg: Package) => void;
        const firstPromise = new Promise<Package>((resolve) => {
          resolveFirst = resolve;
        });
        const firstPkg = { ...getMockPackage('19'), version: '1.0.0' };
        const secondPkg = { ...getMockPackage('19'), version: '2.0.0' };

        vi.mocked(API).getPackage.mockReturnValueOnce(firstPromise).mockResolvedValueOnce(secondPkg);
        vi.mocked(API).trackView.mockResolvedValue(null);

        const memoryRouter = createMemoryRouter(
          [
            {
              path: '/packages/:repositoryKind/:repositoryName/:packageName/:version',
              element: <PackageView />,
            },
          ],
          { initialEntries: ['/packages/helm/repo/pkg/1.0.0'] }
        );

        render(<RouterProvider router={memoryRouter} />);
        expect(API.getPackage).toHaveBeenCalledTimes(1);

        // Navigate to 2.0.0 before 1.0.0 resolves
        await act(async () => {
          await memoryRouter.navigate('/packages/helm/repo/pkg/2.0.0');
          await Promise.resolve();
          await Promise.resolve();
        });
        expect(API.getPackage).toHaveBeenCalledTimes(2);

        // Resolve stale 1.0.0 fetch after 2.0.0 has already resolved
        await act(async () => {
          resolveFirst(firstPkg);
          await Promise.resolve();
          await Promise.resolve();
        });

        act(() => {
          vi.advanceTimersByTime(TRACK_VIEW_DWELL_MS);
        });

        expect(API.trackView).toHaveBeenCalledTimes(1);
        expect(API.trackView).toHaveBeenCalledWith('id', '2.0.0');
      } finally {
        vi.useFakeTimers({
          now: fixedDate,
          toFake: ['Date'],
        });
      }
    });

    it('calls getViews', async () => {
      const mockPackage = getMockPackage('20');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
      vi.mocked(API).getViews.mockResolvedValue({ '1.0.0': { '2021-12-09': 1 } });

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
        expect(API.getViews).toHaveBeenCalledTimes(1);
        expect(API.getViews).toHaveBeenCalledWith('id');
      });

      expect(await screen.findByText('Views over the last 30 days')).toBeInTheDocument();
      expect(screen.getAllByText('Chart')).toHaveLength(2);
      expect(screen.getByText('See details')).toBeInTheDocument();
      expect(screen.getByText('(all versions)')).toBeInTheDocument();
    });
  });

  describe('when getPackage fails', () => {
    it('generic error', async () => {
      vi.mocked(API).getPackage.mockRejectedValue({
        kind: ErrorKind.Other,
      });

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const noData = await screen.findByRole('alert');
      expect(noData).toBeInTheDocument();
      expect(noData).toHaveTextContent(/An error occurred getting this package, please try again later./i);
    });

    it('not found package', async () => {
      vi.mocked(API).getPackage.mockRejectedValue({
        kind: ErrorKind.NotFound,
      });

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const noData = await screen.findByRole('alert');
      expect(noData).toBeInTheDocument();
      expect(noData).toHaveTextContent('Sorry, the package you requested was not found.');
      expect(
        screen.getByText(
          'The package you are looking for may have been deleted by the provider, or it may now belong to a different repository. Please try searching for it, as it may help locating the package in a different repository or discovering other alternatives.'
        )
      ).toBeInTheDocument();
    });
  });

  describe('Repository button', () => {
    it('renders repository link', async () => {
      const mockPackage = getMockPackage('5');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      const link = await screen.findByTestId('repoLink');
      expect(link).toBeInTheDocument();
      await userEvent.click(link);
      expect(mockUseNavigate).toHaveBeenCalledTimes(1);
      expect(mockUseNavigate).toHaveBeenCalledWith({
        pathname: '/packages/search',
        search: prepareQueryString({
          pageNumber: 1,
          filters: {
            repo: [mockPackage.repository.name],
          },
          deprecated: mockPackage.deprecated,
        }),
      });
    });
  });

  describe('Readme', () => {
    it('does not render it when readme is null and displays no data message', async () => {
      const mockPackage = getMockPackage('7');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      const noData = await screen.findByRole('alert');
      expect(noData).toBeInTheDocument();
      expect(noData).toHaveTextContent('This package version does not provide a README file');
      expect(screen.queryByTestId('readme')).toBeNull();
    });

    it('renders it correctly', async () => {
      const mockPackage = getMockPackage('8');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const readme = await screen.findByTestId('readme');
      expect(readme).toBeInTheDocument();
      expect(readme).toHaveTextContent(mockPackage.readme!);
    });
  });

  describe('Labels', () => {
    it('renders Verified Publisher label', async () => {
      const mockPackage = getMockPackage('9');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findAllByText('Pretty name')).toHaveLength(2);

      expect(await screen.findByTestId('Verified publisher badge')).toBeInTheDocument();
    });
  });

  describe('Category label', () => {
    it('renders category label', async () => {
      const mockPackage = { ...getMockPackage('9'), category: 9, categoryDisplayName: 'Analytics' };
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      expect(await screen.findByText('Analytics')).toBeInTheDocument();
      expect(screen.getByLabelText('Filter by Analytics')).toBeInTheDocument();
      expect(screen.getByTestId('repoIconLabelLink').firstChild).toHaveClass('me-2');
    });

    it('renders kind label with wider spacing when package has no category', async () => {
      const mockPackage = { ...getMockPackage('9'), category: undefined, categoryDisplayName: undefined };
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      expect(await screen.findAllByText('Pretty name')).toHaveLength(2);
      expect(screen.getByTestId('repoIconLabelLink').firstChild).toHaveClass('me-3');
    });
  });

  describe('Helm package', () => {
    it('renders CRDs button when are defined', async () => {
      const mockPackage = getMockPackage('10');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findAllByText('Pretty name')).toHaveLength(2);

      expect(await screen.findByText('CRDs')).toBeInTheDocument();
    });
  });

  describe('OLM package', () => {
    it('renders CRDs button from crds prop when is defined', async () => {
      const mockPackage = getMockPackage('11');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const crdsMatches = await screen.findAllByText('Akka Cluster Operator');
      expect(crdsMatches.length).toBeGreaterThanOrEqual(2);

      expect(await screen.findByText('CRDs')).toBeInTheDocument();
    });
  });

  describe('Falco rules', () => {
    it('renders rules properly', async () => {
      const mockPackage = getMockPackage('12');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const falcoMatches = await screen.findAllByText('CVE-2019-14287');
      expect(falcoMatches.length).toBeGreaterThanOrEqual(2);
      expect(await screen.findByText('Rules')).toBeInTheDocument();
    });
  });

  describe('Tekton task', () => {
    it('renders task properly', async () => {
      const mockPackage = getMockPackage('13');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const tektonMatches = await screen.findAllByText('Tekton CLI');
      expect(tektonMatches.length).toBeGreaterThanOrEqual(2);

      expect(await screen.findByText('Manifest')).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Open Manifest' })).toBeInTheDocument();

      expect(await screen.findByText('Examples')).toBeInTheDocument();
      expect(await screen.findByText('Supported Platforms')).toBeInTheDocument();
      const platforms = screen.getAllByTestId('platformBadge');
      expect(platforms).toHaveLength(3);
    });
  });

  describe('Krew kubectl plugin', () => {
    it('renders plugin properly', async () => {
      const mockPackage = getMockPackage('14');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      const krewMatches = await screen.findAllByText('advise-psp');
      expect(krewMatches.length).toBeGreaterThanOrEqual(3);
      expect(await screen.findByText('Manifest')).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Copy to clipboard' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Download' })).toBeInTheDocument();
    });
  });

  describe('Related packages', () => {
    describe('Render', () => {
      it('renders component', async () => {
        const mockPackage = getMockPackage('15');
        vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
        const mockPackages = getMockRelatedPackages('1');
        vi.mocked(API).searchPackages.mockResolvedValue(mockPackages);

        render(
          <Router>
            <PackageView />
          </Router>
        );

        await waitFor(() => {
          expect(API.getPackage).toHaveBeenCalledTimes(1);
          expect(API.searchPackages).toHaveBeenCalledTimes(1);
          expect(API.searchPackages).toHaveBeenCalledWith(
            {
              filters: {},
              limit: 9,
              offset: 0,
              tsQueryWeb: 'test or key1 or key2',
            },
            false
          );
        });
        expect(await screen.findByText('Related packages')).toBeInTheDocument();
      });
    });

    it('excludes selected package from search results list', async () => {
      const mockPackage = getMockPackage('15');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
      const mockPackages = getMockRelatedPackages('2');
      vi.mocked(API).searchPackages.mockResolvedValue(mockPackages);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
        expect(API.searchPackages).toHaveBeenCalledTimes(1);
      });
      expect(await screen.findAllByTestId('relatedPackageLink')).toHaveLength(6);
    });

    it('renders only 8 related packages', async () => {
      const mockPackage = getMockPackage('15');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
      const mockPackages = getMockRelatedPackages('3');
      vi.mocked(API).searchPackages.mockResolvedValue(mockPackages);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(screen.queryAllByTestId('relatedPackageLink')).toHaveLength(8);
      });
    });

    describe('does not render', () => {
      it('when related packages list is empty', async () => {
        const mockPackage = getMockPackage('15');
        vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
        const mockPackages = getMockRelatedPackages('4');
        vi.mocked(API).searchPackages.mockResolvedValue(mockPackages);

        render(
          <Router>
            <PackageView />
          </Router>
        );

        await waitFor(() => {
          expect(API.getPackage).toHaveBeenCalledTimes(1);
          expect(API.searchPackages).toHaveBeenCalledTimes(1);
        });

        await waitFor(() => {
          expect(screen.queryAllByTestId('relatedPackageLink')).toHaveLength(0);
        });
      });

      it('when list contains only selected package', async () => {
        const mockPackage = getMockPackage('15');
        vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
        const mockPackages = getMockRelatedPackages('5');
        vi.mocked(API).searchPackages.mockResolvedValue(mockPackages);

        render(
          <Router>
            <PackageView />
          </Router>
        );

        await waitFor(() => {
          expect(API.getPackage).toHaveBeenCalledTimes(1);
          expect(API.searchPackages).toHaveBeenCalledTimes(1);
        });

        await waitFor(() => {
          expect(screen.queryAllByTestId('relatedPackageLink')).toHaveLength(0);
        });
      });

      it('when SearchPackages call fails', async () => {
        const mockPackage = getMockPackage('15');
        vi.mocked(API).getPackage.mockResolvedValue(mockPackage);
        vi.mocked(API).searchPackages.mockRejectedValue(null);

        render(
          <Router>
            <PackageView />
          </Router>
        );

        await waitFor(() => {
          expect(API.getPackage).toHaveBeenCalledTimes(1);
          expect(API.searchPackages).toHaveBeenCalledTimes(1);
        });

        await waitFor(() => {
          expect(screen.queryAllByTestId('relatedPackageLink')).toHaveLength(0);
        });
      });
    });
  });

  describe('Special section', () => {
    it('renders recommended pkgs', async () => {
      const mockPackage = getMockPackage('16');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findByTestId('more-details-section')).toBeInTheDocument();
      expect(screen.getByText(/recommended by the publisher/)).toBeInTheDocument();

      const pkgs = await screen.findAllByTestId('recommended-pkg');
      expect(pkgs).toHaveLength(2);
      expect(pkgs[0]).toHaveTextContent('artifact-hub');
      expect(pkgs[1]).toHaveTextContent('kube-prometheus-stack');
    });

    it('renders only recommended pkgs with valid urls', async () => {
      const mockPackage = getMockPackage('16a');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findByTestId('more-details-section')).toBeInTheDocument();
      expect(screen.getByText(/recommended by the publisher/)).toBeInTheDocument();

      const pkgs = await screen.findAllByTestId('recommended-pkg');
      expect(pkgs).toHaveLength(1);
      expect(pkgs[0]).toHaveTextContent('artifact-hub');
    });

    it('does not renders recommended pkgs with not valid urls', async () => {
      const mockPackage = getMockPackage('16b');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findAllByText('Pretty name')).toHaveLength(2);

      expect(screen.queryByTestId('more-details-section')).toBeNull();
    });

    it('does not render when recommended and production usage are undefined', async () => {
      const mockPackage = getMockPackage('18');
      vi.mocked(API).getPackage.mockResolvedValue(mockPackage);

      render(
        <Router>
          <PackageView />
        </Router>
      );

      await waitFor(() => {
        expect(API.getPackage).toHaveBeenCalledTimes(1);
      });

      expect(await screen.findAllByText('Pretty name')).toHaveLength(2);

      await waitFor(() => {
        expect(screen.queryAllByTestId('more-details-section')).toHaveLength(0);
      });
    });
  });
});
