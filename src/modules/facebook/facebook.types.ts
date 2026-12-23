export interface FacebookVideo {
    quality: string;
    url: string;
    size: number;
    fSize: string;
}

export interface FacebookImage {
    url: string;
    width: number;
    height: number;
}

export interface FacebookVideoInfo {
    thumbnail: string;
    videos: FacebookVideo[];
    images: FacebookImage[];
    /** Photos in the post; higher than images.length when some could not be read. */
    photoCount: number;
}
