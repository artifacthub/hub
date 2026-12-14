import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import API from '../../../api';
import { AppCtx } from '../../../context/AppCtx';
import { ErrorKind, Repository, RepositoryKind } from '../../../types';
import { hasClassContaining } from '../../../utils/testUtils';
import Modal from './Modal';
vi.mock('../../../api');

const onAuthErrorMock = jest.fn();
const onSuccessMock = jest.fn();
const scrollIntoViewMock = jest.fn();

window.HTMLElement.prototype.scrollIntoView = scrollIntoViewMock;

const defaultProps = {
  open: true,
  onAuthError: onAuthErrorMock,
  onSuccess: onSuccessMock,
  onClose: jest.fn(),
};

const repoMock: Repository = {
  kind: 0,
  name: 'repoTest',
  displayName: 'Repo test',
  url: 'http://test.repo',
  branch: null,
  disabled: false,
  scannerDisabled: false,
  authUser: null,
  authPass: null,
};

const repoMock1: Repository = {
  kind: 1,
  name: 'repoTest',
  displayName: 'Repo test',
  url: 'https://github.com/repo/test',
  branch: '',
  disabled: false,
  scannerDisabled: false,
  authUser: null,
  authPass: null,
};

const mockCtx = {
  user: { alias: 'test', email: 'test@test.com', passwordSet: true },
  prefs: {
    controlPanel: {
      selectedOrg: 'orgTest',
    },
    search: { limit: 60 },
    theme: {
      configured: 'light',
      effective: 'light',
    },
    notifications: {
      lastDisplayedTime: null,
      enabled: true,
      displayed: [],
    },
  },
};

describe('Repository Modal - repositories section', () => {
  afterEach(() => {
    jest.resetAllMocks();
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    delete (window as any).config;
  });

  it('creates snapshot', () => {
    const { asFragment } = render(<Modal {...defaultProps} />);
    expect(asFragment()).toMatchSnapshot();
  });

  describe('Render', () => {
    it('renders component', () => {
      render(<Modal {...defaultProps} />);

      const form = screen.getByTestId('repoForm');
      expect(form).toBeInTheDocument();
      expect(screen.getByRole('textbox', { name: /Name/ })).toBeInTheDocument();
      expect(screen.getByRole('textbox', { name: 'Display name' })).toBeInTheDocument();
      expect(screen.getByRole('textbox', { name: /Url/ })).toBeInTheDocument();
      expect(screen.getByRole('switch', { name: 'Disabled' })).toBeInTheDocument();
    });

    it('renders component with existing repo', () => {
      render(<Modal {...defaultProps} repository={repoMock} />);

      const form = screen.getByTestId('repoForm');
      expect(form).toBeInTheDocument();
      expect(screen.getByDisplayValue(repoMock.name)).toBeInTheDocument();
      expect(screen.getByDisplayValue(repoMock.displayName!)).toBeInTheDocument();
      expect(screen.getByDisplayValue(repoMock.url)).toBeInTheDocument();
      expect(screen.getByRole('switch', { name: 'Disabled' })).toBeInTheDocument();
    });

    it('renders private not Helm charts or Container image repo', () => {
      Object.defineProperty(document, 'querySelector', {
        value: () => ({
          getAttribute: () => 'true',
        }),
        writable: true,
      });

      render(
        <Modal {...defaultProps} repository={{ ...repoMock, kind: RepositoryKind.HelmPlugin, authPass: 'pass123' }} />
      );

      expect(screen.getByText('Update repository')).toBeInTheDocument();
      expect(screen.getByText('Update')).toBeInTheDocument();
      expect(screen.getByText('Authentication token')).toBeInTheDocument();
      expect(screen.queryByRole('textbox', { name: 'Username' })).toBeNull();
    });

    it('displays warning about repo url', async () => {
      render(<Modal {...defaultProps} repository={{ ...repoMock, kind: RepositoryKind.OLM }} />);

      expect(screen.getByText(/Please DO NOT include the git hosting platform specific parts/)).toBeInTheDocument();
      expect(screen.getByText('tree/branch')).toBeInTheDocument();

      await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'https://github.com/test/tree/test');

      const warning = await screen.findByText(/Please DO NOT include the git hosting platform specific parts/);
      expect(hasClassContaining(warning, 'animatedWarning')).toBe(true);
    });

    describe('Add repo', () => {
      it('calls add repo', async () => {
        Object.defineProperty(document, 'querySelector', {
          value: () => false,
          writable: true,
        });

        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockResolvedValue(null);
        render(<Modal {...defaultProps} />);

        expect(screen.getByText('Add repository')).toBeInTheDocument();
        expect(screen.getByText('Add')).toBeInTheDocument();
        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), 'Pretty name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'http://test.com');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
          expect(API.addRepository).toHaveBeenCalledWith(
            {
              name: 'name',
              url: 'http://test.com',
              branch: null,
              displayName: 'Pretty name',
              kind: 0,
              disabled: false,
              scannerDisabled: false,
              authUser: null,
              authPass: null,
            },
            undefined
          );
        });

        await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
      });

      it('does not allow adding an OLM repository with an oci url', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        render(<Modal {...defaultProps} />);

        await userEvent.selectOptions(
          screen.getByRole('combobox', { name: 'kind-select' }),
          RepositoryKind.OLM.toString()
        );
        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'oci://registry.io/namespace/index');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        expect(
          await screen.findByText('Please enter a valid repository url for this repository kind')
        ).toBeInTheDocument();
        expect(API.addRepository).not.toHaveBeenCalled();
      });

      it('calls add repo for org', async () => {
        Object.defineProperty(document, 'querySelector', {
          value: () => false,
          writable: true,
        });

        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockResolvedValue(null);
        render(
          <AppCtx.Provider value={{ ctx: mockCtx, dispatch: jest.fn() }}>
            <Modal {...defaultProps} />
          </AppCtx.Provider>
        );

        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), 'Pretty name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'http://test.com');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
          expect(API.addRepository).toHaveBeenCalledWith(
            {
              name: 'name',
              url: 'http://test.com',
              branch: null,
              displayName: 'Pretty name',
              kind: 0,
              disabled: false,
              scannerDisabled: false,
              authUser: null,
              authPass: null,
            },
            'orgTest'
          );
        });

        await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
      });

      it('displays default Api error', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockRejectedValue({
          kind: ErrorKind.Other,
        });

        const component = <Modal {...defaultProps} />;
        const { rerender } = render(component);

        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), 'Pretty name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'http://test.com');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
        });

        rerender(component);

        await waitFor(() => expect(scrollIntoViewMock).toHaveBeenCalledTimes(1));
        expect(
          screen.getByText('An error occurred adding the repository, please try again later.')
        ).toBeInTheDocument();
      });

      it('displays custom Api error', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockRejectedValue({
          kind: ErrorKind.Other,
          message: 'custom error',
        });

        const component = <Modal {...defaultProps} />;
        const { rerender } = render(component);

        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), 'Pretty name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'http://test.com');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
        });

        rerender(component);

        await waitFor(() => expect(scrollIntoViewMock).toHaveBeenCalledTimes(1));
        expect(screen.getByText('An error occurred adding the repository: custom error')).toBeInTheDocument();
      });

      it('calls onAuthError when error is UnauthorizedError', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockRejectedValue({
          kind: ErrorKind.Unauthorized,
        });
        render(<Modal {...defaultProps} />);

        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), 'Pretty name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'http://test.com');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
        });

        await waitFor(() => expect(onAuthErrorMock).toHaveBeenCalledTimes(1));
      });
    });

    describe('Update repository', () => {
      it('calls update repository', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).updateRepository.mockResolvedValue(null);
        render(<Modal {...defaultProps} repository={repoMock} />);

        expect(screen.getByText('Update repository')).toBeInTheDocument();
        expect(screen.getByText('Update')).toBeInTheDocument();
        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.clear(displayNameInput);
        await userEvent.type(displayNameInput, 'Pretty name');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        await waitFor(() => {
          expect(API.updateRepository).toHaveBeenCalledTimes(1);
          expect(API.updateRepository).toHaveBeenCalledWith(
            {
              ...repoMock,
              displayName: 'Pretty name',
            },
            undefined
          );
        });

        await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
      });

      it('calls update repository when OLM repository is already using an oci url', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).updateRepository.mockResolvedValue(null);
        const olmRepoMock = { ...repoMock, kind: RepositoryKind.OLM, url: 'oci://registry.io/namespace/index' };
        render(<Modal {...defaultProps} repository={olmRepoMock} />);

        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.clear(displayNameInput);
        await userEvent.type(displayNameInput, 'Pretty name');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        await waitFor(() => {
          expect(API.updateRepository).toHaveBeenCalledTimes(1);
          expect(API.updateRepository).toHaveBeenCalledWith(
            expect.objectContaining({ url: olmRepoMock.url, displayName: 'Pretty name' }),
            undefined
          );
        });
      });

      it('does not allow setting an oci url on OLM repository', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        const olmRepoMock = { ...repoMock, kind: RepositoryKind.OLM, url: 'https://github.com/org/repo' };
        render(<Modal {...defaultProps} repository={olmRepoMock} />);

        const urlInput = screen.getByRole('textbox', { name: /Url/ });
        await userEvent.clear(urlInput);
        await userEvent.type(urlInput, 'oci://registry.io/namespace/index');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        expect(
          await screen.findByText('Please enter a valid repository url for this repository kind')
        ).toBeInTheDocument();
        expect(API.updateRepository).not.toHaveBeenCalled();
      });

      it('calls update repository for org', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).updateRepository.mockResolvedValue(null);
        render(
          <AppCtx.Provider value={{ ctx: mockCtx, dispatch: jest.fn() }}>
            <Modal {...defaultProps} repository={repoMock} />
          </AppCtx.Provider>
        );

        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.clear(displayNameInput);
        await userEvent.type(displayNameInput, 'Pretty name');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        await waitFor(() => {
          expect(API.updateRepository).toHaveBeenCalledTimes(1);
          expect(API.updateRepository).toHaveBeenCalledWith(
            {
              ...repoMock,
              displayName: 'Pretty name',
            },
            'orgTest'
          );
        });

        await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
      });

      it('displays default Api error', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).updateRepository.mockRejectedValue({
          kind: ErrorKind.Other,
        });

        const component = <Modal {...defaultProps} repository={repoMock} />;
        const { rerender } = render(component);

        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.clear(displayNameInput);
        await userEvent.type(displayNameInput, 'Pretty name');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        await waitFor(() => {
          expect(API.updateRepository).toHaveBeenCalledTimes(1);
        });

        rerender(component);

        await waitFor(() => expect(scrollIntoViewMock).toHaveBeenCalledTimes(1));
        expect(
          await screen.findByText('An error occurred updating the repository, please try again later.')
        ).toBeInTheDocument();
      });

      it('displays custom Api error message', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).updateRepository.mockRejectedValue({
          kind: ErrorKind.Other,
          message: 'custom error',
        });

        const component = <Modal {...defaultProps} repository={repoMock} />;
        const { rerender } = render(component);

        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.clear(displayNameInput);
        await userEvent.type(displayNameInput, 'Pretty name');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        await waitFor(() => {
          expect(API.updateRepository).toHaveBeenCalledTimes(1);
        });

        rerender(component);

        await waitFor(() => expect(scrollIntoViewMock).toHaveBeenCalledTimes(1));
        expect(screen.getByText('An error occurred updating the repository: custom error')).toBeInTheDocument();
      });

      it('calls onAuthError when error is UnauthorizedError', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(true);
        vi.mocked(API).updateRepository.mockRejectedValue({
          kind: ErrorKind.Unauthorized,
        });
        render(<Modal {...defaultProps} repository={repoMock} />);

        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.clear(displayNameInput);
        await userEvent.type(displayNameInput, 'Pretty name');
        await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

        await waitFor(() => {
          expect(API.updateRepository).toHaveBeenCalledTimes(1);
        });

        await waitFor(() => expect(onAuthErrorMock).toHaveBeenCalledTimes(1));
      });
    });

    describe('Disable repository', () => {
      it('new repo', async () => {
        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockResolvedValue(null);
        render(<Modal {...defaultProps} />);

        expect(screen.getByText('Add repository')).toBeInTheDocument();
        expect(screen.getByText('Add')).toBeInTheDocument();
        const nameInput = screen.getByRole('textbox', { name: /Name/ });
        await userEvent.type(nameInput, 'name');
        const displayNameInput = screen.getByRole('textbox', { name: 'Display name' });
        await userEvent.type(displayNameInput, 'Pretty name');
        const urlInput = screen.getByRole('textbox', { name: /Url/ });
        await userEvent.type(urlInput, 'http://test.com');

        const toggle = screen.getByRole('switch', { name: 'Disabled' });
        expect(toggle).toBeInTheDocument();
        expect(toggle).not.toBeChecked();
        await userEvent.click(toggle);

        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
          expect(API.addRepository).toHaveBeenCalledWith(
            {
              name: 'name',
              url: 'http://test.com',
              branch: null,
              displayName: 'Pretty name',
              kind: 0,
              disabled: true,
              scannerDisabled: false,
              authUser: null,
              authPass: null,
            },
            undefined
          );
        });

        await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
      });

      describe('existing repo', () => {
        it('confirms action', async () => {
          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);

          render(
            <AppCtx.Provider value={{ ctx: mockCtx, dispatch: jest.fn() }}>
              <Modal {...defaultProps} repository={repoMock} />
            </AppCtx.Provider>
          );

          const toggle = screen.getByRole('switch', { name: 'Disabled' });
          expect(toggle).toBeInTheDocument();
          expect(toggle).not.toBeChecked();
          await userEvent.click(toggle);

          expect(await screen.findByText('Disable repository')).toBeInTheDocument();
          expect(screen.getByText(/Please read this carefully./)).toBeInTheDocument();
          expect(screen.getByText('This operation cannot be undone.')).toBeInTheDocument();
          expect(screen.getByRole('textbox')).toBeInTheDocument();
          expect(screen.getByRole('button', { name: 'Disable repository' })).toBeInTheDocument();

          await userEvent.type(screen.getByRole('textbox'), 'repoTest');
          await userEvent.click(screen.getByRole('button', { name: 'Disable repository' }));

          await waitFor(() => {
            expect(screen.getByText('Update repository')).toBeInTheDocument();
          });

          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock,
                disabled: true,
              },
              'orgTest'
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('does not confirm action', async () => {
          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);

          render(
            <AppCtx.Provider value={{ ctx: mockCtx, dispatch: jest.fn() }}>
              <Modal {...defaultProps} repository={repoMock} />
            </AppCtx.Provider>
          );

          const toggle = screen.getByRole('switch', { name: 'Disabled' });
          expect(toggle).toBeInTheDocument();
          expect(toggle).not.toBeChecked();
          await userEvent.click(toggle);

          expect(await screen.findByText('Disable repository')).toBeInTheDocument();

          expect(screen.getByText(/Please read this carefully./)).toBeInTheDocument();
          expect(screen.getByText('This operation cannot be undone.')).toBeInTheDocument();
          expect(screen.getByRole('textbox')).toBeInTheDocument();
          expect(screen.getByRole('button', { name: 'Disable repository' })).toBeInTheDocument();

          await userEvent.type(screen.getByRole('textbox'), 'repoTest');
          await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));

          await waitFor(() => {
            expect(screen.getByText('Update repository')).toBeInTheDocument();
          });

          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock,
              },
              'orgTest'
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('does not render confirmation info', async () => {
          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);

          render(
            <AppCtx.Provider value={{ ctx: mockCtx, dispatch: jest.fn() }}>
              <Modal
                {...defaultProps}
                repository={{
                  ...repoMock,
                  disabled: true,
                }}
              />
            </AppCtx.Provider>
          );

          const toggle = screen.getByRole('switch', { name: 'Disabled' });
          expect(toggle).toBeInTheDocument();
          expect(toggle).toBeChecked();
          await userEvent.click(toggle);

          await waitFor(() => {
            expect(toggle).not.toBeChecked();
          });

          await userEvent.click(toggle);

          await waitFor(() => {
            expect(toggle).toBeChecked();
          });
        });
      });
    });

    describe('When allowPrivateRepositories is true', () => {
      const credentialsRemovedText =
        /Current credentials will be removed when you update the repository\. To replace them, enter new ones below\./;

      it('renders Add repo for Helm charts', () => {
        Object.defineProperty(document, 'querySelector', {
          value: () => ({
            getAttribute: () => 'true',
          }),
          writable: true,
        });

        render(<Modal {...defaultProps} />);

        const form = screen.getByTestId('repoForm');
        expect(form).toBeInTheDocument();
        expect(screen.getByRole('textbox', { name: 'Username' })).toBeInTheDocument();
        expect(screen.getByTestId('authPassInput')).toBeInTheDocument();
      });

      it('calls add repo for Helm charts', async () => {
        Object.defineProperty(document, 'querySelector', {
          value: () => ({
            getAttribute: () => 'true',
          }),
          writable: true,
        });

        vi.mocked(API).checkAvailability.mockResolvedValue(false);
        vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
        vi.mocked(API).addRepository.mockResolvedValue(null);
        render(<Modal {...defaultProps} />);

        expect(screen.getByText('Add repository')).toBeInTheDocument();
        expect(screen.getByText('Add')).toBeInTheDocument();
        await userEvent.type(screen.getByRole('textbox', { name: /Name/ }), 'name');
        await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), 'Pretty name');
        await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), 'http://test.com');
        await userEvent.type(screen.getByRole('textbox', { name: 'Username' }), 'username');
        await userEvent.type(screen.getByTestId('authPassInput'), 'pass123');
        await userEvent.click(screen.getByRole('button', { name: 'Add repository' }));

        await waitFor(() => {
          expect(API.addRepository).toHaveBeenCalledTimes(1);
          expect(API.addRepository).toHaveBeenCalledWith(
            {
              name: 'name',
              url: 'http://test.com',
              branch: null,
              displayName: 'Pretty name',
              kind: 0,
              disabled: false,
              scannerDisabled: false,
              authUser: 'username',
              authPass: 'pass123',
            },
            undefined
          );
        });

        await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
      });

      describe('Update repo with credentials', () => {
        it('when not reset credentials', async () => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

          expect(screen.getByText('Update repository')).toBeInTheDocument();
          expect(screen.getByText('Update')).toBeInTheDocument();

          expect(
            screen.getByText(
              /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/
            )
          ).toBeInTheDocument();

          const resetBtn = screen.getByRole('button', { name: 'Reset credentials' });
          expect(resetBtn).toBeInTheDocument();

          await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), '1');
          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock,
                displayName: 'Repo test1',
                authUser: '=',
                authPass: '=',
              },
              undefined
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('when reset credentials with empty values', async () => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

          expect(screen.getByText('Update repository')).toBeInTheDocument();
          expect(screen.getByText('Update')).toBeInTheDocument();

          expect(
            screen.getByText(
              /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/
            )
          ).toBeInTheDocument();

          const resetBtn = screen.getByRole('button', { name: 'Reset credentials' });
          expect(resetBtn).toBeInTheDocument();

          expect(screen.queryByText(credentialsRemovedText)).toBeNull();

          await userEvent.click(resetBtn);
          expect(screen.getByText(credentialsRemovedText)).toBeInTheDocument();

          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock,
                authUser: null,
                authPass: null,
              },
              undefined
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('when reset credentials with new values', async () => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

          expect(screen.getByText('Update repository')).toBeInTheDocument();
          expect(screen.getByText('Update')).toBeInTheDocument();

          expect(
            screen.getByText(
              /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/
            )
          ).toBeInTheDocument();

          const resetBtn = screen.getByRole('button', { name: 'Reset credentials' });
          expect(resetBtn).toBeInTheDocument();

          await userEvent.click(resetBtn);

          await userEvent.type(screen.getByTestId('authUserInput'), 'new-user');
          await userEvent.type(screen.getByTestId('authPassInput'), 'new-pass');

          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock,
                authUser: 'new-user',
                authPass: 'new-pass',
              },
              undefined
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('when credentials with token pass after resetting pass', async () => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock1, private: true }} />);

          expect(screen.getByText('Update repository')).toBeInTheDocument();
          expect(screen.getByText('Update')).toBeInTheDocument();

          expect(
            screen.getByText(
              /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/
            )
          ).toBeInTheDocument();

          const resetBtn = screen.getByRole('button', { name: 'Reset credentials' });
          expect(resetBtn).toBeInTheDocument();

          await userEvent.click(resetBtn);

          expect(screen.getByText('Authentication token')).toBeInTheDocument();
          expect(screen.getByText('Authentication token used in private git based repositories.')).toBeInTheDocument();

          await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), '1');
          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock1,
                displayName: 'Repo test1',
                authUser: null,
                authPass: null,
              },
              undefined
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('when credentials with same token pass', async () => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock1, private: true }} />);

          expect(screen.getByText('Update repository')).toBeInTheDocument();
          expect(screen.getByText('Update')).toBeInTheDocument();

          expect(
            screen.getByText(
              /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/
            )
          ).toBeInTheDocument();

          await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), '1');
          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock1,
                displayName: 'Repo test1',
                authUser: '=',
                authPass: '=',
              },
              undefined
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it('when credentials with token pass after resetting pass and add a new pass', async () => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).saveImage.mockResolvedValue({ imageId: '123' });
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock1, private: true }} />);

          expect(screen.getByText('Update repository')).toBeInTheDocument();
          expect(screen.getByText('Update')).toBeInTheDocument();

          expect(
            screen.getByText(
              /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/
            )
          ).toBeInTheDocument();

          const resetBtn = screen.getByRole('button', { name: 'Reset credentials' });
          expect(resetBtn).toBeInTheDocument();

          await userEvent.click(resetBtn);

          expect(screen.getByText('Authentication token')).toBeInTheDocument();
          expect(screen.getByText('Authentication token used in private git based repositories.')).toBeInTheDocument();

          await userEvent.type(screen.getByTestId('authPassInput'), 'new-pass');
          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
            expect(API.updateRepository).toHaveBeenCalledWith(
              {
                ...repoMock1,
                authUser: null,
                authPass: 'new-pass',
              },
              undefined
            );
          });

          await waitFor(() => expect(onSuccessMock).toHaveBeenCalledTimes(1));
        });

        it.each([
          { kindName: 'Kagent', kind: RepositoryKind.Kagent, url: 'http://test.repo' },
          { kindName: 'Container', kind: RepositoryKind.Container, url: 'oci://registry.io/namespace/repo' },
        ])('keeps the username and password stored in $kindName repositories', async ({ kind, url }) => {
          Object.defineProperty(document, 'querySelector', {
            value: () => ({
              getAttribute: () => 'true',
            }),
            writable: true,
          });

          vi.mocked(API).checkAvailability.mockResolvedValue(true);
          vi.mocked(API).updateRepository.mockResolvedValue(null);
          render(<Modal {...defaultProps} repository={{ ...repoMock, kind, url, private: true }} />);

          await userEvent.type(screen.getByRole('textbox', { name: 'Display name' }), '1');
          await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

          await waitFor(() => {
            expect(API.updateRepository).toHaveBeenCalledTimes(1);
          });
          expect(vi.mocked(API).updateRepository.mock.calls[0][0]).toMatchObject({
            kind,
            url,
            displayName: 'Repo test1',
            authUser: '=',
            authPass: '=',
          });
        });

        describe('when the url is changed', () => {
          const keptCredentialsText =
            /This repository is private and has some credentials set\. Current credentials cannot be viewed, but you can/;
          const keptIfEmptyText =
            /This repository is private and has some credentials set\. Current credentials will be kept if nothing is entered below; otherwise, they will be replaced in full with the values provided\. To remove them, you can/;
          const credentialsRequiredText =
            /This repository is private and its url has been changed, so its credentials must be provided again/;

          const changeUrlEnterCredentialsAndRestore = async (user?: string, pass?: string) => {
            const urlInput = screen.getByRole('textbox', { name: /Url/ });
            await userEvent.type(urlInput, '/');
            if (user) {
              await userEvent.type(screen.getByTestId('authUserInput'), user);
            }
            if (pass) {
              await userEvent.type(screen.getByTestId('authPassInput'), pass);
            }
            await userEvent.type(urlInput, '{backspace}');
            return urlInput;
          };

          beforeEach(() => {
            Object.defineProperty(document, 'querySelector', {
              value: () => ({
                getAttribute: () => 'true',
              }),
              writable: true,
            });

            // The new url is not used by any other repository
            vi.mocked(API).checkAvailability.mockResolvedValue(false);
            vi.mocked(API).updateRepository.mockResolvedValue(null);
          });

          it('asks for the credentials again and sends the ones provided', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            expect(screen.getByText(keptCredentialsText)).toBeInTheDocument();
            expect(screen.queryByTestId('authPassInput')).toBeNull();

            await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), '/other');

            expect(screen.queryByText(keptCredentialsText)).toBeNull();
            expect(screen.getByText(credentialsRequiredText)).toBeInTheDocument();

            await userEvent.type(screen.getByTestId('authUserInput'), 'new-user');
            await userEvent.type(screen.getByTestId('authPassInput'), 'new-pass');
            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  url: 'http://test.repo/other',
                  authUser: 'new-user',
                  authPass: 'new-pass',
                },
                undefined
              );
            });
          });

          it('does not keep the credentials stored when none are provided', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), '/other');
            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  url: 'http://test.repo/other',
                  authUser: null,
                  authPass: null,
                },
                undefined
              );
            });
          });

          it('asks for the authentication token again in git based repositories', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock1, private: true }} />);

            await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), '/path');

            expect(screen.getByText(credentialsRequiredText)).toBeInTheDocument();
            expect(screen.getByText('Authentication token')).toBeInTheDocument();

            await userEvent.type(screen.getByTestId('authPassInput'), 'new-token');
            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock1,
                  url: 'https://github.com/repo/test/path',
                  authUser: null,
                  authPass: 'new-token',
                },
                undefined
              );
            });
          });

          it('sends the credentials provided even if the original url is restored', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');

            expect(screen.queryByText(keptCredentialsText)).toBeNull();
            expect(screen.getByText(keptIfEmptyText)).toBeInTheDocument();
            expect(screen.getByTestId('authUserInput')).toHaveValue('new-user');

            // The fields are still displayed while the credentials are edited
            await userEvent.clear(screen.getByTestId('authUserInput'));
            await userEvent.clear(screen.getByTestId('authPassInput'));
            expect(screen.queryByText(keptCredentialsText)).toBeNull();
            expect(screen.getByText(keptIfEmptyText)).toBeInTheDocument();
            await userEvent.type(screen.getByTestId('authUserInput'), 'new-user');
            await userEvent.type(screen.getByTestId('authPassInput'), 'new-pass');

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: 'new-user',
                  authPass: 'new-pass',
                },
                undefined
              );
            });
          });

          it.each([
            { label: 'username only', user: 'new-user', pass: undefined, expectedUser: 'new-user', expectedPass: null },
            { label: 'password only', user: undefined, pass: 'new-pass', expectedUser: null, expectedPass: 'new-pass' },
          ])(
            'replaces stored credentials when $label is entered and the original url is restored',
            async ({ user, pass, expectedUser, expectedPass }) => {
              render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

              await changeUrlEnterCredentialsAndRestore(user, pass);

              expect(screen.getByText(keptIfEmptyText)).toBeInTheDocument();
              await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

              await waitFor(() => {
                expect(API.updateRepository).toHaveBeenCalledTimes(1);
                expect(API.updateRepository).toHaveBeenCalledWith(
                  {
                    ...repoMock,
                    authUser: expectedUser,
                    authPass: expectedPass,
                  },
                  undefined
                );
              });
            }
          );

          it('keeps the credentials stored when new ones are entered, the original url is restored and the fields are cleared', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            // Change url, enter credentials and restore the original url
            await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');

            // Clear the entered credentials and submit
            await userEvent.clear(screen.getByTestId('authUserInput'));
            await userEvent.clear(screen.getByTestId('authPassInput'));

            expect(screen.getByText(keptIfEmptyText)).toBeInTheDocument();
            expect(screen.getByRole('button', { name: 'Reset credentials' })).toBeInTheDocument();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: '=',
                  authPass: '=',
                },
                undefined
              );
            });
          });

          it('removes the credentials stored when reset after restoring the original url', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            // Change url, enter credentials and restore the original url
            await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');

            // Explicitly reset credentials and submit
            await userEvent.click(screen.getByRole('button', { name: 'Reset credentials' }));

            expect(screen.queryByText(keptIfEmptyText)).toBeNull();
            expect(screen.getByText(credentialsRemovedText)).toBeInTheDocument();
            expect(screen.getByTestId('authUserInput')).toHaveValue('');
            expect(screen.getByTestId('authPassInput')).toHaveValue('');

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: null,
                  authPass: null,
                },
                undefined
              );
            });
          });

          it('removes the credentials stored when reset after restoring the original url and clearing the fields', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');
            await userEvent.clear(screen.getByTestId('authUserInput'));
            await userEvent.clear(screen.getByTestId('authPassInput'));

            // Reset after fields are already empty so stored credentials are removed
            await userEvent.click(screen.getByRole('button', { name: 'Reset credentials' }));
            expect(screen.queryByText(keptIfEmptyText)).toBeNull();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: null,
                  authPass: null,
                },
                undefined
              );
            });
          });

          it('keeps the authentication token in git based repositories when cleared after restoring the original url', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock1, private: true }} />);

            await changeUrlEnterCredentialsAndRestore(undefined, 'new-token');
            await userEvent.clear(screen.getByTestId('authPassInput'));
            expect(screen.getByText(keptIfEmptyText)).toBeInTheDocument();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock1,
                  authUser: '=',
                  authPass: '=',
                },
                undefined
              );
            });
          });

          it('removes the authentication token in git based repositories when reset after restoring the original url', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock1, private: true }} />);

            await changeUrlEnterCredentialsAndRestore(undefined, 'new-token');
            await userEvent.click(screen.getByRole('button', { name: 'Reset credentials' }));

            expect(screen.queryByText(keptIfEmptyText)).toBeNull();
            expect(screen.getByTestId('authPassInput')).toHaveValue('');

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock1,
                  authUser: null,
                  authPass: null,
                },
                undefined
              );
            });
          });

          it('requires credentials again when the url changes after restoring it and clearing the fields', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            // Change url, enter credentials, restore url and clear fields
            const urlInput = await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');
            await userEvent.clear(screen.getByTestId('authUserInput'));
            await userEvent.clear(screen.getByTestId('authPassInput'));

            // Change url again and submit without credentials
            await userEvent.type(urlInput, '/other');

            expect(screen.queryByText(keptIfEmptyText)).toBeNull();
            expect(screen.getByText(credentialsRequiredText)).toBeInTheDocument();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  url: 'http://test.repo/other',
                  authUser: '',
                  authPass: '',
                },
                undefined
              );
            });
          });

          it('collapses back to the summary when the url is changed again, cleared and restored', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            const urlInput = await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');
            await userEvent.type(urlInput, '/');
            await userEvent.clear(screen.getByTestId('authUserInput'));
            await userEvent.clear(screen.getByTestId('authPassInput'));
            await userEvent.type(urlInput, '{backspace}');

            expect(screen.getByText(keptCredentialsText)).toBeInTheDocument();
            expect(screen.queryByTestId('authUserInput')).toBeNull();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: '=',
                  authPass: '=',
                },
                undefined
              );
            });
          });

          it('preserves the restored state and allows resetting and re-entering credentials after disable confirmation', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await changeUrlEnterCredentialsAndRestore('new-user', 'new-pass');

            // Unmount and remount the form via disable confirmation
            await userEvent.click(screen.getByRole('switch', { name: 'Disabled' }));
            await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }));

            expect(await screen.findByText(keptIfEmptyText)).toBeInTheDocument();
            expect(screen.getByTestId('authUserInput')).toHaveValue('new-user');
            expect(screen.getByTestId('authPassInput')).toHaveValue('new-pass');

            // Reset the remounted fields, enter new values and submit
            await userEvent.click(screen.getByRole('button', { name: 'Reset credentials' }));
            expect(screen.getByTestId('authUserInput')).toHaveValue('');
            expect(screen.getByTestId('authPassInput')).toHaveValue('');

            await userEvent.type(screen.getByTestId('authUserInput'), 'other-user');
            await userEvent.type(screen.getByTestId('authPassInput'), 'other-pass');
            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: 'other-user',
                  authPass: 'other-pass',
                },
                undefined
              );
            });
          });

          it('keeps the credentials stored when the ones entered are removed and the original url is restored', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            const urlInput = screen.getByRole('textbox', { name: /Url/ });
            await userEvent.type(urlInput, '/');
            await userEvent.type(screen.getByTestId('authPassInput'), 'p');
            await userEvent.type(screen.getByTestId('authPassInput'), '{backspace}');
            await userEvent.type(urlInput, '{backspace}');

            expect(screen.getByText(keptCredentialsText)).toBeInTheDocument();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: '=',
                  authPass: '=',
                },
                undefined
              );
            });
          });

          it('sends the credentials provided when they were reset before changing the url', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await userEvent.click(screen.getByRole('button', { name: 'Reset credentials' }));
            await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), '/other');
            expect(screen.queryByText(credentialsRemovedText)).toBeNull();
            expect(screen.getByText(credentialsRequiredText)).toBeInTheDocument();

            await userEvent.type(screen.getByTestId('authUserInput'), 'new-user');
            await userEvent.type(screen.getByTestId('authPassInput'), 'new-pass');
            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  url: 'http://test.repo/other',
                  authUser: 'new-user',
                  authPass: 'new-pass',
                },
                undefined
              );
            });
          });

          it('keeps the url changed and asks for the credentials after the disable confirmation', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), '/other');
            await userEvent.type(screen.getByTestId('authUserInput'), 'new-user');
            await userEvent.type(screen.getByTestId('authPassInput'), 'new-pass');

            // The form is not rendered while the confirmation is displayed
            await userEvent.click(screen.getByRole('switch', { name: 'Disabled' }));
            await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }));

            expect(await screen.findByRole('textbox', { name: /Url/ })).toHaveValue('http://test.repo/other');
            expect(screen.getByText(credentialsRequiredText)).toBeInTheDocument();
            expect(screen.getByTestId('authUserInput')).toHaveValue('new-user');

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  url: 'http://test.repo/other',
                  authUser: 'new-user',
                  authPass: 'new-pass',
                },
                undefined
              );
            });
          });

          it('keeps the credentials stored when private repositories are not allowed', async () => {
            Object.defineProperty(document, 'querySelector', {
              value: () => ({
                getAttribute: () => 'false',
              }),
              writable: true,
            });

            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            await userEvent.type(screen.getByRole('textbox', { name: /Url/ }), '/other');

            // Credentials cannot be edited, so they are not asked for
            expect(screen.queryByText(credentialsRequiredText)).toBeNull();
            expect(screen.queryByTestId('authPassInput')).toBeNull();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  url: 'http://test.repo/other',
                  authUser: '=',
                  authPass: '=',
                },
                undefined
              );
            });
          });

          it('keeps the credentials stored when the original url is restored', async () => {
            render(<Modal {...defaultProps} repository={{ ...repoMock, private: true }} />);

            const urlInput = screen.getByRole('textbox', { name: /Url/ });
            await userEvent.type(urlInput, '/');
            expect(screen.getByText(credentialsRequiredText)).toBeInTheDocument();

            await userEvent.type(urlInput, '{backspace}');
            expect(screen.queryByText(credentialsRequiredText)).toBeNull();
            expect(screen.getByText(keptCredentialsText)).toBeInTheDocument();

            await userEvent.click(screen.getByRole('button', { name: 'Update repository' }));

            await waitFor(() => {
              expect(API.updateRepository).toHaveBeenCalledTimes(1);
              expect(API.updateRepository).toHaveBeenCalledWith(
                {
                  ...repoMock,
                  authUser: '=',
                  authPass: '=',
                },
                undefined
              );
            });
          });
        });
      });
    });
  });
});
