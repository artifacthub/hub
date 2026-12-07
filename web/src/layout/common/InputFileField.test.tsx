import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MdImage } from 'react-icons/md';
import { vi } from 'vitest';

import API from '../../api';
import { ErrorKind } from '../../types';
import alertDispatcher from '../../utils/alertDispatcher';
import InputFileField from './InputFileField';
vi.mock('../../api');
vi.mock('../../utils/alertDispatcher');

const MAX_IMAGE_SIZE = 2 * 1024 * 1024;

const onImageChangeMock = jest.fn();
const onAuthErrorMock = jest.fn();

const defaultProps = {
  name: 'test',
  label: 'message',
  circularCrop: false,
  onAuthError: onAuthErrorMock,
  onImageChange: onImageChangeMock,
};

describe('InputFileField', () => {
  afterEach(() => {
    jest.resetAllMocks();
  });

  it('creates snapshot', () => {
    const { asFragment } = render(<InputFileField {...defaultProps} />);
    expect(asFragment()).toMatchSnapshot();
  });

  it('renders proper content', () => {
    render(<InputFileField {...defaultProps} />);
    expect(screen.getByLabelText(defaultProps.label)).toBeInTheDocument();
    expect(screen.getByLabelText('message')).toBeInTheDocument();
    expect(screen.getByLabelText('message')).toHaveClass('d-none');
    expect(screen.getByRole('button', { name: 'Add image' })).toBeInTheDocument();
    expect(screen.getByTestId('defaultIcon')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Add image' })).toHaveProperty('type', 'button');
  });

  it('renders custom placeholder icon', () => {
    render(<InputFileField {...defaultProps} placeholderIcon={<MdImage />} />);
    expect(screen.queryByTestId('defaultIcon')).toBeNull();
  });

  it('calls saveImage to click saveOriginalBtn button', async () => {
    vi.mocked(API).saveImage.mockResolvedValue({ imageId: '16782' });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File(['(image)'], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    expect(await screen.findByRole('dialog')).toHaveClass('d-block');

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    await userEvent.click(saveBtn);

    await waitFor(() => expect(API.saveImage).toHaveBeenCalledTimes(1));

    expect(onImageChangeMock).toHaveBeenCalledTimes(1);
    expect(onImageChangeMock).toHaveBeenCalledWith('16782');
  });

  it('calls alertDispatcher when an error occurred to save image', async () => {
    vi.mocked(API).saveImage.mockRejectedValue({ kind: ErrorKind.Other });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File(['(image)'], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    expect(await screen.findByRole('dialog')).toHaveClass('d-block');

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    await userEvent.click(saveBtn);

    await waitFor(() => expect(API.saveImage).toHaveBeenCalledTimes(1));

    expect(alertDispatcher.postAlert).toHaveBeenCalledTimes(1);
    expect(alertDispatcher.postAlert).toHaveBeenCalledWith({
      type: 'danger',
      message: 'An error occurred saving the image, please try again later.',
    });
  });

  it('displays the reason when the image is rejected', async () => {
    vi.mocked(API).saveImage.mockRejectedValue({ kind: ErrorKind.Other, message: 'image too large' });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File(['(image)'], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    await userEvent.click(saveBtn);

    await waitFor(() => expect(API.saveImage).toHaveBeenCalledTimes(1));

    expect(alertDispatcher.postAlert).toHaveBeenCalledTimes(1);
    expect(alertDispatcher.postAlert).toHaveBeenCalledWith({
      type: 'danger',
      message: 'An error occurred saving the image: image too large',
    });
  });

  it('calls onAuthError when UnauthorizedError is returned', async () => {
    vi.mocked(API).saveImage.mockRejectedValue({
      kind: ErrorKind.Unauthorized,
    });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File(['(image)'], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    expect(await screen.findByRole('dialog')).toHaveClass('d-block');

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    await userEvent.click(saveBtn);

    await waitFor(() => expect(API.saveImage).toHaveBeenCalledTimes(1));

    expect(onAuthErrorMock).toHaveBeenCalledTimes(1);
  });

  it('saves svg images without cropping them', async () => {
    vi.mocked(API).saveImage.mockResolvedValue({ imageId: '16782' });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File(['<svg xmlns="http://www.w3.org/2000/svg"></svg>'], 'logo.svg', { type: 'image/svg+xml' });
    await userEvent.upload(input, file);

    await waitFor(() => expect(API.saveImage).toHaveBeenCalledTimes(1));

    expect(screen.queryByRole('dialog')).toBeNull();
    expect(onImageChangeMock).toHaveBeenCalledWith('16782');
  });

  it('does not save svg images larger than the size allowed', async () => {
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File([new Uint8Array(MAX_IMAGE_SIZE + 1)], 'logo.svg', { type: 'image/svg+xml' });
    await userEvent.upload(input, file);

    await waitFor(() => expect(alertDispatcher.postAlert).toHaveBeenCalledTimes(1));

    expect(alertDispatcher.postAlert).toHaveBeenCalledWith({
      type: 'danger',
      message: 'Sorry, images larger than 2MB are not accepted',
    });
    expect(API.saveImage).not.toHaveBeenCalled();
    // Cleared so that the same file can be selected again once edited
    expect(input).toHaveProperty('value', '');
  });

  it('saves the original image when it is as large as the size allowed', async () => {
    vi.mocked(API).saveImage.mockResolvedValue({ imageId: '16782' });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File([new Uint8Array(MAX_IMAGE_SIZE)], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    await userEvent.click(saveBtn);

    await waitFor(() => expect(API.saveImage).toHaveBeenCalledTimes(1));

    expect(alertDispatcher.postAlert).not.toHaveBeenCalled();
  });

  it('does not save the original image when it is larger than the size allowed', async () => {
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File([new Uint8Array(MAX_IMAGE_SIZE + 1)], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    await userEvent.click(saveBtn);

    // The dialog stays open so that the image can be cropped instead
    expect(alertDispatcher.postAlert).toHaveBeenCalledTimes(1);
    expect(alertDispatcher.postAlert).toHaveBeenCalledWith({
      type: 'danger',
      message: 'The original image is larger than 2MB, please crop it instead.',
    });
    expect(API.saveImage).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveClass('d-block');
    expect(screen.getByRole('button', { name: 'Save original' })).toBeEnabled();
  });

  it('does not submit the form it is rendered in when saving the original image', async () => {
    const onSubmitMock = jest.fn((e) => e.preventDefault());
    render(
      <form onSubmit={onSubmitMock}>
        <InputFileField {...defaultProps} />
      </form>
    );
    const input = screen.getByLabelText('message');
    const file = new File([new Uint8Array(MAX_IMAGE_SIZE + 1)], 'testImage.png', { type: 'image/png' });
    await userEvent.upload(input, file);

    const saveBtn = await screen.findByRole('button', { name: 'Save original' });
    expect(saveBtn).toHaveProperty('type', 'button');
    await userEvent.click(saveBtn);

    expect(alertDispatcher.postAlert).toHaveBeenCalledTimes(1);
    expect(onSubmitMock).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveClass('d-block');
  });

  it('calls alertDispatcher when file is not an image', async () => {
    vi.mocked(API).saveImage.mockResolvedValue({ imageId: '16782' });
    render(<InputFileField {...defaultProps} />);
    const input = screen.getByLabelText('message');
    const file = new File(['(text)'], 'text.txt', { type: 'text/text' });
    await userEvent.upload(input, file);

    await waitFor(() => expect(alertDispatcher.postAlert).toHaveBeenCalledTimes(1));
    expect(alertDispatcher.postAlert).toHaveBeenCalledWith({
      type: 'danger',
      message: 'Sorry, only images are accepted',
    });
    expect(input).toHaveProperty('value', '');
  });
});
